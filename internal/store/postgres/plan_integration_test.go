//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

func TestPlanCreateReadRoundTrip(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	in := samplePlan(f, sc, "Round trip")

	out := createPlan(t, in, f.dc)

	got, err := newPlanStore().Get(context.Background(), f.dc, out.ID, nil)
	require.NoError(t, err)

	assert.Equal(t, "Round trip", got.Name)
	assert.Equal(t, "desc", got.Description)
	assert.Equal(t, in.Types, got.Types)
	assert.Equal(t, int32(1), got.Priority)
	assert.False(t, got.Enabled)
	assert.Nil(t, got.EnabledAt, "a plan created disabled has never been enabled")
	assert.Equal(t, int16(50), got.VolumePercent)
	require.NotNil(t, got.DueIn)
	assert.Equal(t, 48*time.Hour, *got.DueIn)
	require.Len(t, got.Conditions, 1)
	assert.Equal(t, "queue", got.Conditions[0].Column)
	assert.JSONEq(t, `[1,2]`, string(got.Conditions[0].Value))
	assert.Equal(t, &model.Lookup{ID: int64(sc.ID), Name: "Form"}, got.Scorecard)
	assert.ElementsMatch(t, []model.Lookup{{ID: f.owner, Name: "Owner"}, {ID: f.other, Name: "other"}}, got.EvaluatorUsers)
	assert.ElementsMatch(t, []int64{f.owner, f.other}, got.EvaluatorUserIDs)
	assert.Equal(t, []model.Lookup{{ID: f.teamA, Name: "Alpha"}}, got.EvaluatorTeams)
	assert.Equal(t, []int64{f.teamA}, got.EvaluatorTeamIDs)
	assert.Equal(t, &model.Lookup{ID: f.owner, Name: "Owner"}, got.Creator)
	assert.Equal(t, f.dc, got.DomainID)
	assert.Equal(t, out, got, "Create returns what Get returns")
}

func TestPlanCreateDefaults(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	in := samplePlan(f, sc, "Bare")
	in.Description = ""
	in.DueIn = nil
	in.EvaluatorUserIDs = nil

	got := createPlan(t, in, f.dc)

	assert.Empty(t, got.Description)
	assert.Nil(t, got.DueIn, "no due date")
	assert.Empty(t, got.EvaluatorUsers)
	assert.Equal(t, 1, countPlanRows(t, "audit.plan_evaluator_team", got.ID))
}

func TestPlanCreateEnabled(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	in := samplePlan(f, sc, "Enabled plan")
	in.Enabled = true

	got := createPlan(t, in, f.dc)

	assert.True(t, got.Enabled)
	require.NotNil(t, got.EnabledAt)
	assert.WithinDuration(t, time.Now(), *got.EnabledAt, time.Minute)
}

func TestPlanDuplicateName(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	createPlan(t, samplePlan(f, sc, "Twice"), f.dc)

	_, err := newPlanStore().Create(context.Background(), f.dc, samplePlan(f, sc, "Twice"), nil)
	requireCode(t, err, "audit.plan.name_exists", codes.AlreadyExists)

	g := newFixture(t)
	createPlan(t, samplePlan(g, create(t, g, "Form"), "Twice"), g.dc)
}

func TestPlanScorecardChecks(t *testing.T) {
	f := newFixture(t)
	g := newFixture(t)
	sc := create(t, f, "Calls only")
	s := newPlanStore()
	ctx := context.Background()

	foreign := samplePlan(f, create(t, g, "Foreign"), "Foreign scorecard")
	_, err := s.Create(ctx, f.dc, foreign, nil)
	requireCode(t, err, "audit.plan.scorecard_unknown", codes.InvalidArgument)

	chats := samplePlan(f, sc, "Chats")
	chats.Types = []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeChat}
	chats.Enabled = true
	_, err = s.Create(ctx, f.dc, chats, nil)
	requireCode(t, err, "audit.plan.scorecard_types_unsupported", codes.InvalidArgument)

	exec(t, `UPDATE audit.scorecard SET enabled = false WHERE id = $1`, sc.ID)

	on := samplePlan(f, sc, "On with disabled scorecard")
	on.Enabled = true
	_, err = s.Create(ctx, f.dc, on, nil)
	requireCode(t, err, "audit.plan.scorecard_disabled", codes.FailedPrecondition)

	// A disabled plan may point at a disabled scorecard.
	createPlan(t, samplePlan(f, sc, "Off with disabled scorecard"), f.dc)

	items, _, err := s.List(ctx, f.dc, &model.PlanSearch{})
	require.NoError(t, err)
	assert.Len(t, items, 1, "failed creates leave nothing behind")
}

func TestPlanScorecardRBAC(t *testing.T) {
	f := newFixture(t)
	visible := create(t, f, "Visible")
	hidden := create(t, f, "Hidden")
	s := newPlanStore()
	ctx := context.Background()
	rbac := &store.RBAC{Roles: []int64{f.other}}

	exec(t, `INSERT INTO audit.scorecard_acl (dc, object, subject, access) VALUES ($1, $2, $3, $4)`,
		f.dc, visible.ID, f.other, store.AccessRead)

	_, err := s.Create(ctx, f.dc, samplePlan(f, hidden, "On hidden"), rbac)
	requireCode(t, err, "audit.plan.scorecard_unknown", codes.InvalidArgument)

	plan, err := s.Create(ctx, f.dc, samplePlan(f, visible, "On visible"), rbac)
	require.NoError(t, err)

	setScorecard := func(planID int64, sc *model.ScorecardView) error {
		_, err := s.Patch(ctx, f.dc, planID, rbac, func(p *model.Plan) error {
			p.ScorecardID = sc.ID

			return nil
		})

		return err
	}

	requireCode(t, setScorecard(plan.ID, hidden), "audit.plan.scorecard_unknown", codes.InvalidArgument)

	onHidden := createPlan(t, samplePlan(f, hidden, "Made by another user"), f.dc)
	require.NoError(t, setEnabled(f.dc, onHidden.ID, true), "enabling needs no access to the scorecard")
	require.NoError(t, setScorecard(onHidden.ID, hidden), "a plan keeps its scorecard without access to it")
	require.NoError(t, setScorecard(onHidden.ID, visible))
	requireCode(t, setScorecard(onHidden.ID, hidden), "audit.plan.scorecard_unknown", codes.InvalidArgument)
}

func TestPlanUnknownEvaluators(t *testing.T) {
	f := newFixture(t)
	g := newFixture(t)
	sc := create(t, f, "Form")
	s := newPlanStore()
	ctx := context.Background()

	deleted := f.dc*1000 + 9
	exec(t, `INSERT INTO directory.wbt_user (id, dc, name, deleted_at) VALUES ($1, $2, 'Gone', now())`, deleted, f.dc)

	for name, mutate := range map[string]func(p *model.Plan){
		"user of another domain": func(p *model.Plan) { p.EvaluatorUserIDs = []int64{f.owner, g.owner} },
		"missing user":           func(p *model.Plan) { p.EvaluatorUserIDs = []int64{f.dc*1000 + 99} },
		"deleted user":           func(p *model.Plan) { p.EvaluatorUserIDs = []int64{deleted} },
		"team of another domain": func(p *model.Plan) { p.EvaluatorTeamIDs = []int64{g.teamA} },
	} {
		in := samplePlan(f, sc, name)
		mutate(in)

		_, err := s.Create(ctx, f.dc, in, nil)
		requireCode(t, err, "audit.plan.evaluator_unknown", codes.InvalidArgument)
	}

	items, _, err := s.List(ctx, f.dc, &model.PlanSearch{})
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestPlanDomainIsolation(t *testing.T) {
	f := newFixture(t)
	g := newFixture(t)
	out := createPlan(t, samplePlan(f, create(t, f, "Form"), "Isolated"), f.dc)
	s := newPlanStore()
	ctx := context.Background()

	_, err := s.Get(ctx, g.dc, out.ID, nil)
	requireCode(t, err, "audit.plan.not_found", codes.NotFound)

	_, err = patchPlan(g.dc, out.ID, &model.Plan{Name: "Hijack"}, model.PlanMaskName)
	requireCode(t, err, "audit.plan.not_found", codes.NotFound)

	requireCode(t, setEnabled(g.dc, out.ID, true), "audit.plan.not_found", codes.NotFound)

	err = s.Delete(ctx, g.dc, out.ID)
	requireCode(t, err, "audit.plan.not_found", codes.NotFound)

	items, _, err := s.List(ctx, g.dc, &model.PlanSearch{})
	require.NoError(t, err)
	assert.Empty(t, items)

	got, err := s.Get(ctx, f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, "Isolated", got.Name)
}

func TestPlanPatchFields(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	other := sample(f, "Other form")
	other.Types = []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeChat}
	sc2, err := newStore().Create(context.Background(), f.dc, other)
	require.NoError(t, err)

	out := createPlan(t, samplePlan(f, sc, "Before"), f.dc)

	in := &model.Plan{
		Name: "After", Description: "", Priority: 5, VolumePercent: 100, DueIn: nil, ScorecardID: sc2.ID,
		Types:               []model.InteractionType{model.InteractionTypeChat},
		Conditions:          []model.Condition{{Column: "variable", Value: json.RawMessage(`"csat=1"`)}},
		EvaluatorTeamIDs:    []int64{f.teamB},
		AllowOtherScorecard: true, Transcribe: true, UpdatedBy: f.other,
	}

	got, err := patchPlan(f.dc, out.ID, in, model.PlanMaskAll...)
	require.NoError(t, err)

	assert.Equal(t, "After", got.Name)
	assert.Empty(t, got.Description)
	assert.Equal(t, int32(5), got.Priority)
	assert.Equal(t, int16(100), got.VolumePercent)
	assert.Nil(t, got.DueIn)
	assert.Equal(t, &model.Lookup{ID: int64(sc2.ID), Name: "Other form"}, got.Scorecard)
	assert.Equal(t, in.Types, got.Types)
	require.Len(t, got.Conditions, 1)
	assert.JSONEq(t, `"csat=1"`, string(got.Conditions[0].Value))
	assert.Empty(t, got.EvaluatorUsers)
	assert.Equal(t, []model.Lookup{{ID: f.teamB, Name: "Beta"}}, got.EvaluatorTeams)
	assert.True(t, got.AllowOtherScorecard)
	assert.True(t, got.Transcribe)
	assert.Equal(t, &model.Lookup{ID: f.other, Name: "other"}, got.Updater)
	assert.True(t, got.UpdatedAt.After(out.UpdatedAt) || got.UpdatedAt.Equal(out.UpdatedAt))
	assert.Equal(t, out.CreatedAt, got.CreatedAt)
	assert.Equal(t, 0, countPlanRows(t, "audit.plan_evaluator_user", out.ID))
	assert.Equal(t, 1, countPlanRows(t, "audit.plan_evaluator_team", out.ID))
}

func TestPlanSetEnabled(t *testing.T) {
	f := newFixture(t)
	out := createPlan(t, samplePlan(f, create(t, f, "Form"), "Toggle"), f.dc)

	s := newPlanStore()
	ctx := context.Background()

	on, err := s.SetEnabled(ctx, f.dc, out.ID, f.other, true, false)
	require.NoError(t, err)
	assert.True(t, on.Enabled)
	require.NotNil(t, on.EnabledAt)
	assert.Equal(t, f.other, on.UpdatedBy)

	// Everything except the switch and the update stamp stays.
	want := out.Clone()
	want.Enabled, want.EnabledAt, want.UpdatedAt, want.UpdatedBy = true, on.EnabledAt, on.UpdatedAt, on.UpdatedBy
	assert.Equal(t, want, on.Plan)

	off, err := s.SetEnabled(ctx, f.dc, out.ID, f.other, false, false)
	require.NoError(t, err)
	assert.False(t, off.Enabled)
	assert.Equal(t, on.EnabledAt, off.EnabledAt, "enabled_at is the last switch to On")

	time.Sleep(10 * time.Millisecond)

	again, err := s.SetEnabled(ctx, f.dc, out.ID, f.other, true, false)
	require.NoError(t, err)
	assert.True(t, again.EnabledAt.After(*on.EnabledAt))

	stay, err := s.SetEnabled(ctx, f.dc, out.ID, f.other, true, false)
	require.NoError(t, err)
	assert.Equal(t, again.EnabledAt, stay.EnabledAt, "an enabled plan keeps enabled_at")

	renamed, err := patchPlan(f.dc, out.ID, &model.Plan{Name: "Renamed"}, model.PlanMaskName)
	require.NoError(t, err)
	assert.True(t, renamed.Enabled)
	assert.Equal(t, again.EnabledAt, renamed.EnabledAt)
}

func TestPlanEnableNeedsActiveEvaluator(t *testing.T) {
	f := newFixture(t)
	in := samplePlan(f, create(t, f, "Form"), "Evaluators gone")
	in.EvaluatorTeamIDs = nil
	out := createPlan(t, in, f.dc)
	enable := func() error { return setEnabled(f.dc, out.ID, true) }

	exec(t, `UPDATE directory.wbt_user SET deleted_at = now() WHERE id = ANY($1)`, []int64{f.owner, f.other})
	requireCode(t, enable(), "audit.plan.no_active_evaluators", codes.FailedPrecondition)

	got, err := newPlanStore().Get(context.Background(), f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.False(t, got.Enabled, "the refused enable changes nothing")

	exec(t, `UPDATE directory.wbt_user SET deleted_at = NULL WHERE id = $1`, f.other)
	require.NoError(t, enable(), "one active user is enough")

	// Only the switch to On is checked: an enabled plan can still be edited and disabled.
	exec(t, `UPDATE directory.wbt_user SET deleted_at = now() WHERE id = $1`, f.other)

	_, err = patchPlan(f.dc, out.ID, &model.Plan{Priority: 9}, model.PlanMaskPriority)
	require.NoError(t, err)

	require.NoError(t, setEnabled(f.dc, out.ID, false))
}

func TestPlanChangeEvaluatorsAfterUserDeleted(t *testing.T) {
	f := newFixture(t)
	out := createPlan(t, samplePlan(f, create(t, f, "Form"), "One evaluator gone"), f.dc)

	exec(t, `UPDATE directory.wbt_user SET deleted_at = now() WHERE id = $1`, f.other)

	got, err := newPlanStore().Get(context.Background(), f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, []int64{f.owner}, got.EvaluatorUserIDs, "a deleted user is not shown")
	assert.Equal(t, []model.Lookup{{ID: f.owner, Name: "Owner"}}, got.EvaluatorUsers)

	_, err = patchPlan(f.dc, out.ID, &model.Plan{Priority: 9}, model.PlanMaskPriority)
	require.NoError(t, err)
	assert.Equal(t, 2, countPlanRows(t, "audit.plan_evaluator_user", out.ID), "an unrelated edit keeps the rows")

	got, err = patchPlan(f.dc, out.ID, &model.Plan{EvaluatorUserIDs: got.EvaluatorUserIDs}, model.PlanMaskEvaluators)
	require.NoError(t, err)
	assert.Equal(t, []int64{f.owner}, got.EvaluatorUserIDs)
	assert.Empty(t, got.EvaluatorTeamIDs)
	assert.Equal(t, 1, countPlanRows(t, "audit.plan_evaluator_user", out.ID))
}

func TestPlanWithoutEvaluatorRows(t *testing.T) {
	f := newFixture(t)
	in := samplePlan(f, create(t, f, "Form"), "Evaluators removed")
	in.EvaluatorUserIDs = nil
	in.Enabled = true
	out := createPlan(t, in, f.dc)

	exec(t, `DELETE FROM call_center.cc_team WHERE id = $1`, f.teamA)

	_, err := patchPlan(f.dc, out.ID, &model.Plan{Priority: 9}, model.PlanMaskPriority)
	require.NoError(t, err)

	require.NoError(t, setEnabled(f.dc, out.ID, false))

	requireCode(t, setEnabled(f.dc, out.ID, true), "audit.plan.no_active_evaluators", codes.FailedPrecondition)
}

func TestPlanEnableWithTeamOnly(t *testing.T) {
	f := newFixture(t)
	in := samplePlan(f, create(t, f, "Form"), "Team only")
	in.EvaluatorUserIDs = nil
	out := createPlan(t, in, f.dc)

	require.NoError(t, setEnabled(f.dc, out.ID, true))
}

func TestPlanPatchScorecardChecks(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	in := samplePlan(f, sc, "Checked")
	in.Enabled = true
	out := createPlan(t, in, f.dc)

	_, err := patchPlan(f.dc, out.ID, &model.Plan{Types: []model.InteractionType{model.InteractionTypeChat}}, model.PlanMaskTypes)
	requireCode(t, err, "audit.plan.scorecard_types_unsupported", codes.InvalidArgument)

	exec(t, `UPDATE audit.scorecard SET enabled = false WHERE id = $1`, sc.ID)

	// Unrelated edits and the switch to Off still pass on a disabled scorecard.
	_, err = patchPlan(f.dc, out.ID, &model.Plan{Priority: 3}, model.PlanMaskPriority)
	require.NoError(t, err)

	require.NoError(t, setEnabled(f.dc, out.ID, false))

	requireCode(t, setEnabled(f.dc, out.ID, true), "audit.plan.scorecard_disabled", codes.FailedPrecondition)

	g := newFixture(t)
	_, err = patchPlan(f.dc, out.ID, &model.Plan{ScorecardID: create(t, g, "Foreign").ID}, model.PlanMaskScorecard)
	requireCode(t, err, "audit.plan.scorecard_unknown", codes.InvalidArgument)
}

func TestPlanTypesCheckedOnlyWhenEnabled(t *testing.T) {
	f := newFixture(t)
	calls := create(t, f, "Calls")
	otherCalls := create(t, f, "Other calls")
	chats := create(t, f, "Chats")
	exec(t, `UPDATE audit.scorecard SET types = '{2}' WHERE id = $1`, chats.ID)

	in := samplePlan(f, calls, "Draft")
	in.Types = []model.InteractionType{model.InteractionTypeChat}
	plan := createPlan(t, in, f.dc)

	patch := func(in *model.Plan, mask ...string) error {
		_, err := patchPlan(f.dc, plan.ID, in, mask...)

		return err
	}

	const unsupported = "audit.plan.scorecard_types_unsupported"

	require.NoError(t, patch(&model.Plan{Types: []model.InteractionType{model.InteractionTypeEmail}}, model.PlanMaskTypes))
	require.NoError(t, patch(&model.Plan{ScorecardID: otherCalls.ID}, model.PlanMaskScorecard))
	requireCode(t, setEnabled(f.dc, plan.ID, true), unsupported, codes.InvalidArgument)

	require.NoError(t, patch(&model.Plan{Types: []model.InteractionType{model.InteractionTypeCall}}, model.PlanMaskTypes))
	require.NoError(t, setEnabled(f.dc, plan.ID, true))
	requireCode(t, patch(&model.Plan{ScorecardID: chats.ID}, model.PlanMaskScorecard), unsupported, codes.InvalidArgument)
	require.NoError(t, patch(&model.Plan{ScorecardID: chats.ID, Types: []model.InteractionType{model.InteractionTypeChat}},
		model.PlanMaskScorecard, model.PlanMaskTypes))
	require.NoError(t, setEnabled(f.dc, plan.ID, false))
	require.NoError(t, patch(&model.Plan{Types: []model.InteractionType{model.InteractionTypeCall}}, model.PlanMaskTypes))
}

func TestPlanPatchErrorRollsBack(t *testing.T) {
	f := newFixture(t)
	g := newFixture(t)
	out := createPlan(t, samplePlan(f, create(t, f, "Form"), "Stable"), f.dc)

	_, err := patchPlan(f.dc, out.ID, &model.Plan{Name: "x"}, model.PlanMaskName)
	requireCode(t, err, "audit.plan.name_length", codes.InvalidArgument)

	_, err = patchPlan(f.dc, out.ID, &model.Plan{Name: "Renamed", EvaluatorUserIDs: []int64{g.owner}},
		model.PlanMaskName, model.PlanMaskEvaluators)
	requireCode(t, err, "audit.plan.evaluator_unknown", codes.InvalidArgument)

	got, err := newPlanStore().Get(context.Background(), f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, out, got)
}

func TestPlanPatchDuplicateName(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	createPlan(t, samplePlan(f, sc, "Taken"), f.dc)
	out := createPlan(t, samplePlan(f, sc, "Free"), f.dc)

	_, err := patchPlan(f.dc, out.ID, &model.Plan{Name: "Taken"}, model.PlanMaskName)
	requireCode(t, err, "audit.plan.name_exists", codes.AlreadyExists)
}

func TestPlanSearch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	zeta := create(t, f, "Zeta form")
	alphaIn := sample(f, "Alpha form")
	alphaIn.Types = []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeChat}
	alpha, err := newStore().Create(ctx, f.dc, alphaIn)
	require.NoError(t, err)

	calls := samplePlan(f, zeta, "Calls plan")
	calls.Enabled = true
	callsOut := createPlan(t, calls, f.dc)

	chats := samplePlan(f, alpha, "Chats plan")
	chats.Types = []model.InteractionType{model.InteractionTypeChat}
	createPlan(t, chats, f.dc)

	mixed := samplePlan(f, alpha, "Mixed plan")
	mixed.Types = []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeChat}
	createPlan(t, mixed, f.dc)

	yes, no := true, false

	cases := []struct {
		name   string
		params model.PlanSearch
		want   []string
	}{
		{"default sort is newest first", model.PlanSearch{}, []string{"Mixed plan", "Chats plan", "Calls plan"}},
		{"name match is whole and case-insensitive", model.PlanSearch{Q: "chats*"}, []string{"Chats plan"}},
		{"name without wildcard", model.PlanSearch{Q: "plan"}, []string{}},
		{"types overlap", model.PlanSearch{Types: []model.InteractionType{model.InteractionTypeChat}, Sort: "name"},
			[]string{"Chats plan", "Mixed plan"}},
		{"scorecard", model.PlanSearch{ScorecardIDs: []int64{int64(zeta.ID)}}, []string{"Calls plan"}},
		{"enabled", model.PlanSearch{Enabled: &yes}, []string{"Calls plan"}},
		{"disabled", model.PlanSearch{Enabled: &no, Sort: "name"}, []string{"Chats plan", "Mixed plan"}},
		{"ids", model.PlanSearch{IDs: []int64{callsOut.ID}}, []string{"Calls plan"}},
		{"sort by scorecard name", model.PlanSearch{Sort: "scorecard,name"},
			[]string{"Chats plan", "Mixed plan", "Calls plan"}},
		{"sort by scorecard name descending", model.PlanSearch{Sort: "-scorecard,-name"},
			[]string{"Calls plan", "Mixed plan", "Chats plan"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, searchPlanNames(t, f.dc, tc.params))
		})
	}

	_, _, err = newPlanStore().List(ctx, f.dc, &model.PlanSearch{Sort: "evaluators"})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))

	_, _, err = newPlanStore().List(ctx, f.dc, &model.PlanSearch{Fields: []string{"secret"}})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
}

func TestPlanGetFields(t *testing.T) {
	f := newFixture(t)
	out := createPlan(t, samplePlan(f, create(t, f, "Form"), "Fields"), f.dc)
	s := newPlanStore()
	ctx := context.Background()

	got, err := s.Get(ctx, f.dc, out.ID, []string{"name"})
	require.NoError(t, err)
	assert.Equal(t, "Fields", got.Name)
	assert.Equal(t, "Form", got.Scorecard.Name)
	assert.Nil(t, got.Conditions)
	assert.Nil(t, got.EvaluatorUsers)

	got, err = s.Get(ctx, f.dc, out.ID, []string{"conditions", "volume_percent", "due_in_sec"})
	require.NoError(t, err)
	assert.Len(t, got.Conditions, 1)
	assert.Nil(t, got.EvaluatorUsers)
}

func TestPlanSearchPaging(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")

	for _, name := range []string{"A plan", "B plan", "C plan"} {
		createPlan(t, samplePlan(f, sc, name), f.dc)
	}

	s := newPlanStore()
	ctx := context.Background()

	page, next, err := s.List(ctx, f.dc, &model.PlanSearch{Size: 2, Page: 1, Sort: "name"})
	require.NoError(t, err)
	assert.True(t, next)
	require.Len(t, page, 2)
	assert.Equal(t, "A plan", page[0].Name)

	page, next, err = s.List(ctx, f.dc, &model.PlanSearch{Size: 2, Page: 2, Sort: "name"})
	require.NoError(t, err)
	assert.False(t, next)
	require.Len(t, page, 1)
	assert.Equal(t, "C plan", page[0].Name)
}

func TestPlanSearchFields(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	createPlan(t, samplePlan(f, sc, "Fields"), f.dc)
	s := newPlanStore()
	ctx := context.Background()

	items, _, err := s.List(ctx, f.dc, &model.PlanSearch{})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Nil(t, items[0].Conditions, "conditions only when listed")
	assert.Len(t, items[0].EvaluatorUsers, 2)
	assert.Len(t, items[0].EvaluatorTeams, 1)
	assert.Equal(t, "Form", items[0].Scorecard.Name)

	items, _, err = s.List(ctx, f.dc, &model.PlanSearch{Fields: []string{"name", "pending_count"}})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Nil(t, items[0].EvaluatorUsers, "evaluators only when listed")
	assert.Nil(t, items[0].EvaluatorUserIDs)
	assert.Nil(t, items[0].Conditions)
	assert.Equal(t, "Form", items[0].Scorecard.Name, "the scorecard lookup always comes back")
	assert.Equal(t, int16(50), items[0].VolumePercent, "scalar fields always come back")

	items, _, err = s.List(ctx, f.dc, &model.PlanSearch{Fields: []string{"conditions"}})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Len(t, items[0].Conditions, 1)
	assert.Nil(t, items[0].EvaluatorUsers)
}

func TestPlanDelete(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	out := createPlan(t, samplePlan(f, sc, "Doomed"), f.dc)
	s := newPlanStore()
	ctx := context.Background()

	// The plan blocks the delete of its scorecard, even while disabled.
	err := newStore().Delete(ctx, f.dc, sc.ID, nil)
	requireCode(t, err, "audit.scorecard.used_by_plan", codes.FailedPrecondition)

	require.NoError(t, s.Delete(ctx, f.dc, out.ID))
	assert.Equal(t, 0, countPlanRows(t, "audit.plan_evaluator_user", out.ID))
	assert.Equal(t, 0, countPlanRows(t, "audit.plan_evaluator_team", out.ID))

	err = s.Delete(ctx, f.dc, out.ID)
	requireCode(t, err, "audit.plan.not_found", codes.NotFound)

	require.NoError(t, newStore().Delete(ctx, f.dc, sc.ID, nil), "the scorecard is free once the plan is gone")
}

func TestPlanEvaluatorCascade(t *testing.T) {
	f := newFixture(t)
	out := createPlan(t, samplePlan(f, create(t, f, "Form"), "Cascade"), f.dc)

	exec(t, `DELETE FROM call_center.cc_team WHERE id = $1`, f.teamA)
	exec(t, `DELETE FROM directory.wbt_user WHERE id = $1`, f.other)

	got, err := newPlanStore().Get(context.Background(), f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, []int64{f.owner}, got.EvaluatorUserIDs)
	assert.Empty(t, got.EvaluatorTeamIDs)
}

// The share lock on the scorecard makes the create wait for a concurrent scorecard change and then check
// the committed scorecard, so an enabled plan never lands on a scorecard disabled at the same time.
func TestPlanCreateWaitsForScorecardChange(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	ctx := context.Background()

	db, err := testPM.Primary()
	require.NoError(t, err)

	tx, err := db.Begin(ctx)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `UPDATE audit.scorecard SET enabled = false WHERE id = $1`, sc.ID)
	require.NoError(t, err)

	in := samplePlan(f, sc, "Racing")
	in.Enabled = true

	done := make(chan error, 1)

	go func() {
		_, err := newPlanStore().Create(ctx, f.dc, in, nil)
		done <- err
	}()

	require.True(t, waitForLockWaiters(t, 1, "FOR SHARE"))
	require.NoError(t, tx.Commit(ctx))

	requireCode(t, <-done, "audit.plan.scorecard_disabled", codes.FailedPrecondition)
}

func TestScorecardDisableBlockedByEnabledPlan(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	in := samplePlan(f, sc, "Active")
	in.Enabled = true
	plan := createPlan(t, in, f.dc)

	_, err := disableScorecard(f.dc, sc.ID)
	requireCode(t, err, "audit.scorecard.used_by_enabled_plan", codes.FailedPrecondition)

	got, err := newStore().Read(context.Background(), f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.True(t, got.Enabled, "the refused disable changes nothing")

	// Other edits of the scorecard still pass.
	_, err = newStore().Patch(context.Background(), f.dc, sc.ID, nil, func(s *model.Scorecard, _ bool) error {
		s.Description = "edited"

		return nil
	})
	require.NoError(t, err)

	require.NoError(t, setEnabled(f.dc, plan.ID, false))

	got, err = disableScorecard(f.dc, sc.ID)
	require.NoError(t, err, "a disabled plan does not hold its scorecard")
	assert.False(t, got.Enabled)
}

func TestScorecardDisableIgnoresPlansOfOtherScorecards(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	other := create(t, f, "Other form")
	in := samplePlan(f, other, "Active elsewhere")
	in.Enabled = true
	createPlan(t, in, f.dc)

	_, err := disableScorecard(f.dc, sc.ID)
	require.NoError(t, err)
}

func TestScorecardTypesBlockedByEnabledPlan(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	call, chat, email := model.InteractionTypeCall, model.InteractionTypeChat, model.InteractionTypeEmail

	setTypes := func(types ...model.InteractionType) error {
		_, err := newStore().Patch(context.Background(), f.dc, sc.ID, nil, func(s *model.Scorecard, _ bool) error {
			s.Types = types

			return nil
		})

		return err
	}

	require.NoError(t, setTypes(call, chat))

	calls := samplePlan(f, sc, "Calls")
	calls.Enabled = true
	createPlan(t, calls, f.dc)

	chats := samplePlan(f, sc, "Chats")
	chats.Types = []model.InteractionType{chat}
	chats.Enabled = true
	chatPlan := createPlan(t, chats, f.dc)

	const used = "audit.scorecard.types_used_by_enabled_plan"

	requireCode(t, setTypes(call), used, codes.FailedPrecondition)
	requireCode(t, setTypes(chat), used, codes.FailedPrecondition)
	require.NoError(t, setTypes(call, chat, email), "types can be added")

	require.NoError(t, setEnabled(f.dc, chatPlan.ID, false))
	require.NoError(t, setTypes(call), "a disabled plan does not hold the types")

	requireCode(t, setEnabled(f.dc, chatPlan.ID, true), "audit.plan.scorecard_types_unsupported", codes.InvalidArgument)
}

func TestScorecardDeleteWithoutPlan(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Free form")

	require.NoError(t, newStore().Delete(context.Background(), f.dc, sc.ID, nil))
}

// A plan being enabled holds a share lock on its scorecard: the disable waits for the plan commit, then sees the
// enabled plan and is refused.
func TestScorecardDisableWaitsForPlanEnable(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	ctx := context.Background()

	db, err := testPM.Primary()
	require.NoError(t, err)

	tx, err := db.Begin(ctx)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `SELECT 1 FROM audit.scorecard WHERE id = $1 FOR SHARE`, sc.ID)
	require.NoError(t, err)

	_, err = tx.Exec(ctx, `INSERT INTO audit.plan (domain_id, name, types, conditions, scorecard_id, enabled, created_by)
		VALUES ($1, 'Racing', '{1}', '[]', $2, true, $3)`, f.dc, sc.ID, f.owner)
	require.NoError(t, err)

	done := make(chan error, 1)

	go func() {
		_, err := disableScorecard(f.dc, sc.ID)
		done <- err
	}()

	require.True(t, waitForLockWaiters(t, 1, "FOR UPDATE OF s"))
	require.NoError(t, tx.Commit(ctx))

	requireCode(t, <-done, "audit.scorecard.used_by_enabled_plan", codes.FailedPrecondition)
}

func TestPlanEnableDoesNotDeadlockScorecardDelete(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Form")
	plan := createPlan(t, samplePlan(f, sc, "Racing"), f.dc)
	ctx := context.Background()

	db, err := testPM.Primary()
	require.NoError(t, err)

	tx, err := db.Begin(ctx)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `SELECT 1 FROM audit.scorecard WHERE id = $1 FOR UPDATE`, sc.ID)
	require.NoError(t, err)

	done := make(chan error, 1)

	go func() {
		done <- setEnabled(f.dc, plan.ID, true)
	}()

	require.True(t, waitForLockWaiters(t, 1, "FOR SHARE"))

	_, err = tx.Exec(ctx, `DELETE FROM audit.scorecard WHERE id = $1`, sc.ID)
	requireCode(t, parseScorecardError(err), "audit.scorecard.used_by_plan", codes.FailedPrecondition)
	require.NoError(t, tx.Rollback(ctx))

	require.NoError(t, <-done)
}

// Saving the evaluators must not touch the row of a kept team, and must not hold the row of a removed user while it waits
// for an added one: both deadlock with a delete of these users or teams.
func TestPlanEvaluatorsDoNotDeadlockDeletes(t *testing.T) {
	ctx := context.Background()

	db, err := testPM.Primary()
	require.NoError(t, err)

	t.Run("kept team", func(t *testing.T) {
		f := newFixture(t)
		plan := createPlan(t, samplePlan(f, create(t, f, "Form"), "Racing"), f.dc)

		tx, err := db.Begin(ctx)
		require.NoError(t, err)

		defer func() { _ = tx.Rollback(ctx) }()

		_, err = tx.Exec(ctx, `SELECT 1 FROM call_center.cc_team WHERE id = $1 FOR UPDATE`, f.teamA)
		require.NoError(t, err)

		done := make(chan error, 1)

		go func() {
			_, err := patchPlan(f.dc, plan.ID, &model.Plan{EvaluatorTeamIDs: []int64{f.teamA, f.teamB}}, model.PlanMaskEvaluators)
			done <- err
		}()

		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("the save waits for the delete of a kept team")
		}

		_, err = tx.Exec(ctx, `DELETE FROM call_center.cc_team WHERE id = $1`, f.teamA)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))

		got, err := newPlanStore().Get(ctx, f.dc, plan.ID, nil)
		require.NoError(t, err)
		assert.Equal(t, []int64{f.teamB}, got.EvaluatorTeamIDs)
	})

	t.Run("removed and added users deleted together", func(t *testing.T) {
		f := newFixture(t)
		added := f.dc*1000 + 10
		exec(t, `INSERT INTO directory.wbt_user (id, dc, name) VALUES ($1, $2, 'Added')`, added, f.dc)

		plan := createPlan(t, samplePlan(f, create(t, f, "Form"), "Racing"), f.dc)

		tx, err := db.Begin(ctx)
		require.NoError(t, err)

		defer func() { _ = tx.Rollback(ctx) }()

		both := []int64{f.other, added}
		_, err = tx.Exec(ctx, `SELECT 1 FROM directory.wbt_user WHERE id = ANY($1) FOR UPDATE`, both)
		require.NoError(t, err)

		done := make(chan error, 1)

		go func() {
			_, err := patchPlan(f.dc, plan.ID, &model.Plan{EvaluatorUserIDs: []int64{f.owner, added}}, model.PlanMaskEvaluators)
			done <- err
		}()

		require.True(t, waitForLockWaiters(t, 1, "INSERT INTO audit.plan_evaluator_user"))

		_, err = tx.Exec(ctx, `DELETE FROM directory.wbt_user WHERE id = ANY($1)`, both)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))

		requireCode(t, <-done, "audit.plan.evaluator_unknown", codes.InvalidArgument)
	})
}

func newPlanStore() *PlanStore { return NewPlanStore(testPM) }

// samplePlan is a valid disabled plan on sc: calls, one condition, both fixture users and teamA, due in 2 days.
func samplePlan(f fixture, sc *model.ScorecardView, name string) *model.Plan {
	due := 48 * time.Hour
	return &model.Plan{
		Name: name, Description: "desc", Priority: 1, VolumePercent: 50, DueIn: &due,
		Types:            []model.InteractionType{model.InteractionTypeCall},
		Conditions:       []model.Condition{{Column: "queue", Value: json.RawMessage(`[1,2]`)}},
		ScorecardID:      sc.ID,
		EvaluatorUserIDs: []int64{f.owner, f.other},
		EvaluatorTeamIDs: []int64{f.teamA},
		CreatedBy:        f.owner, UpdatedBy: f.owner,
	}
}

func createPlan(t *testing.T, in *model.Plan, dc int64) *model.PlanView {
	t.Helper()
	require.NoError(t, in.Validate())

	out, err := newPlanStore().Create(context.Background(), dc, in, nil)
	require.NoError(t, err)

	return out
}

// patchPlan applies the mask fields of in, as UpdatePlan does.
func patchPlan(dc, id int64, in *model.Plan, mask ...string) (*model.PlanView, error) {
	return newPlanStore().Patch(context.Background(), dc, id, nil, func(p *model.Plan) error {
		p.Merge(in, mask)
		p.UpdatedBy = in.UpdatedBy

		return p.Validate()
	})
}

func setEnabled(dc, id int64, enabled bool) error {
	_, err := newPlanStore().SetEnabled(context.Background(), dc, id, 0, enabled, false)

	return err
}

func searchPlanNames(t *testing.T, dc int64, p model.PlanSearch) []string {
	t.Helper()

	items, _, err := newPlanStore().List(context.Background(), dc, &p)
	require.NoError(t, err)

	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name)
	}

	return out
}

func countPlanRows(t *testing.T, table string, planID int64) int {
	t.Helper()

	db, err := testPM.Primary()
	require.NoError(t, err)

	var n int
	require.NoError(t, db.QueryRow(context.Background(),
		`SELECT count(*) FROM `+table+` WHERE plan_id = $1`, planID).Scan(&n))

	return n
}

// disableScorecard switches the scorecard off as UpdateScorecard does with the mask enabled.
func disableScorecard(dc int64, id int32) (*model.ScorecardView, error) {
	return newStore().Patch(context.Background(), dc, id, nil, func(sc *model.Scorecard, _ bool) error {
		sc.Enabled = false

		return nil
	})
}
