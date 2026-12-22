package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

func validPlan() *Plan {
	return &Plan{
		Name:             "Inbound calls",
		Types:            []InteractionType{InteractionTypeCall},
		Conditions:       []Condition{{Column: "queue", Value: json.RawMessage(`[1,2]`)}},
		VolumePercent:    MaxPlanVolume,
		DueIn:            ptr(48 * time.Hour),
		ScorecardID:      1,
		EvaluatorUserIDs: []int64{10},
		EvaluatorTeamIDs: []int64{20},
	}
}

func assertErrID(t *testing.T, err error, wantID string) {
	t.Helper()

	require.Error(t, err)

	id, _ := errors.Lookup(err, errors.ErrKeyID)
	assert.Equal(t, wantID, id)

	code, _ := errors.Lookup(err, errors.ErrKeyCode)
	assert.Equal(t, codes.InvalidArgument, code)
}

func TestPlanNormalize(t *testing.T) {
	p := validPlan()
	p.Name = "  Inbound calls  "
	p.Types = []InteractionType{InteractionTypeEmail, InteractionTypeCall}
	p.EvaluatorUserIDs = []int64{3, 1, 3, 2, 1}
	p.EvaluatorTeamIDs = []int64{5, 5}
	p.Conditions[0].Column = " queue "
	p.Normalize()

	assert.Equal(t, "Inbound calls", p.Name)
	assert.Equal(t, []InteractionType{InteractionTypeCall, InteractionTypeEmail}, p.Types)
	assert.Equal(t, []int64{1, 2, 3}, p.EvaluatorUserIDs)
	assert.Equal(t, []int64{5}, p.EvaluatorTeamIDs)
	assert.Equal(t, "queue", p.Conditions[0].Column)
}

func TestPlanValidate(t *testing.T) {
	tests := []struct {
		name   string
		modify func(p *Plan)
		wantID string // empty: valid
	}{
		{"valid", func(*Plan) {}, ""},
		{"name too short", func(p *Plan) { p.Name = "ab" }, "audit.plan.name_length"},
		{"name only spaces", func(p *Plan) { p.Name = "     " }, "audit.plan.name_required"},
		{"name counted in characters", func(p *Plan) { p.Name = strings.Repeat("ї", 256) }, ""},
		{"name too long", func(p *Plan) { p.Name = strings.Repeat("a", 257) }, "audit.plan.name_length"},
		{"description at limit", func(p *Plan) { p.Description = strings.Repeat("ї", 516) }, ""},
		{"description too long", func(p *Plan) { p.Description = strings.Repeat("a", 517) }, "audit.plan.description_length"},
		{"no interaction type", func(p *Plan) { p.Types = nil }, "audit.plan.types_required"},
		{"unknown interaction type", func(p *Plan) { p.Types = []InteractionType{4} }, "audit.plan.types_unknown"},
		{"zero interaction type", func(p *Plan) { p.Types = []InteractionType{0} }, "audit.plan.types_unknown"},
		{"duplicate interaction type", func(p *Plan) {
			p.Types = []InteractionType{InteractionTypeChat, InteractionTypeCall, InteractionTypeChat}
		}, "audit.plan.types_duplicate"},
		{"all interaction types", func(p *Plan) {
			p.Types = []InteractionType{InteractionTypeEmail, InteractionTypeChat, InteractionTypeCall}
		}, ""},
		{"priority zero", func(p *Plan) { p.Priority = 0 }, ""},
		{"priority positive", func(p *Plan) { p.Priority = math.MaxInt32 }, ""},
		{"priority negative", func(p *Plan) { p.Priority = -1 }, "audit.plan.priority_negative"},
		{"no conditions", func(p *Plan) { p.Conditions = nil }, "audit.plan.conditions_required"},
		{"condition without column", func(p *Plan) { p.Conditions[0].Column = "  " }, "audit.plan.condition_column_required"},
		{"condition without value", func(p *Plan) { p.Conditions[0].Value = nil }, "audit.plan.condition_value_invalid"},
		{"condition value invalid JSON", func(p *Plan) {
			p.Conditions[0].Value = json.RawMessage(`{"a":`)
		}, "audit.plan.condition_value_invalid"},
		{"condition value JSON null", func(p *Plan) { p.Conditions[0].Value = json.RawMessage(`null`) }, ""},
		{"condition value at limit", func(p *Plan) {
			p.Conditions[0].Value = json.RawMessage(`"` + strings.Repeat("a", MaxConditionValueSize-2) + `"`)
		}, ""},
		{"condition value too large", func(p *Plan) {
			p.Conditions[0].Value = json.RawMessage(`"` + strings.Repeat("a", MaxConditionValueSize-1) + `"`)
		}, "audit.plan.condition_value_too_large"},
		{"condition value size without spaces", func(p *Plan) {
			p.Conditions[0].Value = json.RawMessage(`[1,` + strings.Repeat(" ", MaxConditionValueSize) + `2]`)
		}, ""},
		{"second condition broken", func(p *Plan) {
			p.Conditions = append(p.Conditions, Condition{Column: "", Value: json.RawMessage(`1`)})
		}, "audit.plan.condition_column_required"},
		{"no evaluators", func(p *Plan) { p.EvaluatorUserIDs, p.EvaluatorTeamIDs = nil, nil }, "audit.plan.evaluators_required"},
		{"only evaluator users", func(p *Plan) { p.EvaluatorTeamIDs = nil }, ""},
		{"only evaluator teams", func(p *Plan) { p.EvaluatorUserIDs = nil }, ""},
		{"evaluator user id zero", func(p *Plan) { p.EvaluatorUserIDs = []int64{0} }, "audit.plan.evaluator_id_invalid"},
		{"evaluator team id negative", func(p *Plan) { p.EvaluatorTeamIDs = []int64{-1} }, "audit.plan.evaluator_id_invalid"},
		{"volume zero", func(p *Plan) { p.VolumePercent = 0 }, "audit.plan.volume_percent_required"},
		{"volume one", func(p *Plan) { p.VolumePercent = 1 }, ""},
		{"volume above all", func(p *Plan) { p.VolumePercent = MaxPlanVolume + 1 }, "audit.plan.volume_percent_range"},
		{"volume negative", func(p *Plan) { p.VolumePercent = -1 }, "audit.plan.volume_percent_range"},
		{"no due date", func(p *Plan) { p.DueIn = nil }, ""},
		{"due in one hour", func(p *Plan) { p.DueIn = ptr(time.Hour) }, ""},
		{"due in far future", func(p *Plan) { p.DueIn = ptr(time.Duration(math.MaxInt64 / int64(time.Hour) * int64(time.Hour))) }, ""},
		{"due in zero", func(p *Plan) { p.DueIn = ptr(time.Duration(0)) }, "audit.plan.due_in_whole_hours"},
		{"due in negative", func(p *Plan) { p.DueIn = ptr(-time.Hour) }, "audit.plan.due_in_whole_hours"},
		{"due in not whole hours", func(p *Plan) { p.DueIn = ptr(90 * time.Minute) }, "audit.plan.due_in_whole_hours"},
		{"no scorecard", func(p *Plan) { p.ScorecardID = 0 }, "audit.plan.scorecard_required"},
		{"negative scorecard", func(p *Plan) { p.ScorecardID = -1 }, "audit.plan.scorecard_required"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validPlan()
			tt.modify(p)
			p.Normalize()

			err := p.Validate()
			if tt.wantID == "" {
				require.NoError(t, err)

				return
			}

			assertErrID(t, err, tt.wantID)
		})
	}
}

func TestPlanValidateNamesTheCondition(t *testing.T) {
	p := validPlan()
	p.Conditions = append(p.Conditions, Condition{Value: json.RawMessage(`1`)})

	err := p.Validate()
	assertErrID(t, err, "audit.plan.condition_column_required")
	assert.EqualError(t, err, "condition 2: column is required")
}

func TestPlanValidateDeduplicatedEvaluatorsPass(t *testing.T) {
	p := validPlan()
	p.EvaluatorUserIDs = []int64{10, 10}
	p.Normalize()

	require.NoError(t, p.Validate())
	assert.Equal(t, []int64{10}, p.EvaluatorUserIDs)
}

func TestPlanCheckScorecardTypes(t *testing.T) {
	p := validPlan()
	p.Types = []InteractionType{InteractionTypeCall, InteractionTypeChat}

	require.NoError(t, p.CheckScorecardTypes([]InteractionType{InteractionTypeCall, InteractionTypeChat}))
	require.NoError(t, p.CheckScorecardTypes([]InteractionType{InteractionTypeEmail, InteractionTypeChat, InteractionTypeCall}))
	assertErrID(t, p.CheckScorecardTypes([]InteractionType{InteractionTypeCall}), "audit.plan.scorecard_types_unsupported")
	assertErrID(t, p.CheckScorecardTypes(nil), "audit.plan.scorecard_types_unsupported")
}

func TestPlanCloneIsDeep(t *testing.T) {
	p := validPlan()
	p.EnabledAt = ptr(time.Unix(100, 0))
	c := p.Clone()

	c.Types[0] = InteractionTypeEmail
	c.Conditions[0].Column = "x"
	c.Conditions[0].Value[0] = '{'
	c.EvaluatorUserIDs[0] = 99
	c.EvaluatorTeamIDs[0] = 99
	*c.DueIn = time.Hour
	*c.EnabledAt = time.Unix(200, 0)

	assert.Equal(t, InteractionTypeCall, p.Types[0])
	assert.Equal(t, "queue", p.Conditions[0].Column)
	assert.JSONEq(t, `[1,2]`, string(p.Conditions[0].Value))
	assert.Equal(t, int64(10), p.EvaluatorUserIDs[0])
	assert.Equal(t, int64(20), p.EvaluatorTeamIDs[0])
	assert.Equal(t, 48*time.Hour, *p.DueIn)
	assert.Equal(t, time.Unix(100, 0), *p.EnabledAt)
}

func TestPlanCloneKeepsNil(t *testing.T) {
	p := validPlan()
	assert.Equal(t, *p, p.Clone())

	empty := &Plan{Name: "Empty"}
	assert.Equal(t, *empty, empty.Clone())
}

func TestPlanMerge(t *testing.T) {
	in := &Plan{
		Name:                "New name",
		Description:         "New description",
		Enabled:             true,
		Types:               []InteractionType{InteractionTypeChat},
		Priority:            7,
		Conditions:          []Condition{{Column: "team", Value: json.RawMessage(`[3]`)}},
		VolumePercent:       25,
		DueIn:               ptr(time.Hour),
		ScorecardID:         2,
		AllowOtherScorecard: true,
		Transcribe:          true,
		EvaluatorUserIDs:    []int64{11},
		EvaluatorTeamIDs:    nil,
	}

	t.Run("all fields", func(t *testing.T) {
		p := validPlan()
		p.ID, p.DomainID, p.CreatedBy = 5, 1, 42

		p.Merge(in, PlanMaskAll)

		want := *in
		want.ID, want.DomainID, want.CreatedBy = 5, 1, 42
		assert.Equal(t, want, *p)
	})

	t.Run("only enabled", func(t *testing.T) {
		p := validPlan()
		before := p.Clone()

		p.Merge(in, []string{PlanMaskEnabled})

		before.Enabled = true
		assert.Equal(t, before, *p)
	})

	t.Run("evaluators replace users and teams together", func(t *testing.T) {
		p := validPlan()

		p.Merge(in, []string{PlanMaskEvaluators})

		assert.Equal(t, []int64{11}, p.EvaluatorUserIDs)
		assert.Empty(t, p.EvaluatorTeamIDs)
	})

	t.Run("due in cleared", func(t *testing.T) {
		p := validPlan()

		p.Merge(&Plan{}, []string{PlanMaskDueInSec})

		assert.Nil(t, p.DueIn)
	})

	t.Run("unknown and empty mask change nothing", func(t *testing.T) {
		p := validPlan()
		before := p.Clone()

		p.Merge(in, []string{"items", "teams", "unknown"})
		p.Merge(in, nil)

		assert.Equal(t, before, *p)
	})
}
