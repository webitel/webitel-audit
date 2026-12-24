package model

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

func scoreCrit(required bool, minV, maxV int16, weight float64) Criterion {
	return Criterion{ID: uuid.New(), Type: CriterionTypeScore, Required: required, Min: minV, Max: maxV, Weight: weight}
}

func optionCrit(required bool, scores ...float32) Criterion {
	c := Criterion{ID: uuid.New(), Type: CriterionTypeChoice, Required: required, Weight: 1}
	for _, s := range scores {
		c.Options = append(c.Options, Option{ID: uuid.New(), Score: s})
	}

	return c
}

func yesCrit(critical bool) Criterion {
	return Criterion{ID: uuid.New(), Type: CriterionTypeYes, Critical: critical, CommentRequired: critical, Weight: 1}
}

func form(cs ...Criterion) *Scorecard {
	out := &Scorecard{}
	for i := range cs {
		out.Items = append(out.Items, Item{Criterion: &cs[i]})
	}

	return out
}

func ans(c Criterion, v float32) Answer { return Answer{CriterionID: c.ID, Score: ptr(v)} }

func pick(c Criterion, i int) Answer { return Answer{CriterionID: c.ID, OptionID: c.Options[i].ID} }

func yes(c Criterion, v bool) Answer { return Answer{CriterionID: c.ID, Yes: ptr(v)} }

func na(c Criterion) Answer { return Answer{CriterionID: c.ID, NA: true} }

func withComment(a Answer, comment string) Answer {
	a.Comment = comment

	return a
}

func requireRatingErr(t *testing.T, err error, wantID string) {
	t.Helper()
	require.Error(t, err)

	id, _ := errors.Lookup(err, errors.ErrKeyID)
	assert.Equal(t, wantID, id)

	code, _ := errors.Lookup(err, errors.ErrKeyCode)
	assert.Equal(t, codes.InvalidArgument, code)
}

func percentOf(v float64) *float64 { return &v }

func TestScore(t *testing.T) {
	req10, opt10, opt10b := scoreCrit(true, 0, 10, 1), scoreCrit(false, 0, 10, 1), scoreCrit(false, 0, 10, 1)
	opt4 := scoreCrit(false, 0, 4, 1)
	frac := scoreCrit(true, -2, 5, 1)
	choice := optionCrit(true, -1, 2.5)
	twin := optionCrit(true, 3, 3)
	twin.Options[1].CommentRequired = true
	plainYes, critYes := yesCrit(false), yesCrit(true)
	critYesNA := yesCrit(true)
	critYesNA.AllowNA = true
	weighted, weighted15 := scoreCrit(true, 0, 10, 2), scoreCrit(true, 0, 10, 1.5)
	naA, naB := scoreCrit(true, 0, 10, 1), scoreCrit(true, 0, 10, 1)
	naA.AllowNA, naB.AllowNA = true, true
	neg5, pos5 := scoreCrit(true, -5, 5, 1), scoreCrit(true, 0, 5, 1)
	penalty := scoreCrit(true, -5, 0, 1)
	negOptions := optionCrit(true, -4, -2)
	five, threeOptions := scoreCrit(true, 0, 5, 1), optionCrit(true, 0, 1, 3)
	grouped := scoreCrit(true, 0, 10, 1)
	groupedForm := &Scorecard{Items: []Item{
		{Group: &Group{ID: uuid.New(), Name: "g", Criteria: []Criterion{grouped}}}, {Criterion: &req10},
	}}
	threshold := scoreCrit(true, 0, 10, 1)
	threshold.CommentRequired, threshold.CommentThreshold = true, ptr(int16(5))

	pts := ScoreUnitPoints

	tests := []struct {
		name    string
		form    *Scorecard
		answers []Answer
		want    ScoreResult
	}{
		{
			name: "optional_missing_leaves_max", form: form(req10, opt10, opt10b), answers: []Answer{ans(req10, 5), ans(opt10, 5)},
			want: ScoreResult{ScoreRequired: percentOf(50), ScoreOptional: percentOf(50)},
		},
		{
			name: "optional_unanswered_leaves_unset", form: form(req10, opt10), answers: []Answer{ans(req10, 5)},
			want: ScoreResult{ScoreRequired: percentOf(50)},
		},
		{
			name: "required_optional_split", form: form(req10, opt4), answers: []Answer{ans(req10, 10), ans(opt4, 1)},
			want: ScoreResult{ScoreRequired: percentOf(100), ScoreOptional: percentOf(25)},
		},
		{
			name: "fraction_inside_scale", form: form(frac), answers: []Answer{ans(frac, 2.5)},
			want: ScoreResult{ScoreRequired: percentOf(50)},
		},
		{
			name: "option_by_id", form: form(choice), answers: []Answer{pick(choice, 1)},
			want: ScoreResult{ScoreRequired: percentOf(100)},
		},
		{
			name: "equal_options_decided_by_id", form: form(twin), answers: []Answer{pick(twin, 0)},
			want: ScoreResult{ScoreRequired: percentOf(100)},
		},
		{
			name: "yes_counted_not_scored_no_optional", form: form(req10, plainYes), answers: []Answer{ans(req10, 5), yes(plainYes, true)},
			want: ScoreResult{ScoreRequired: percentOf(50), SelectYesCount: 1},
		},
		{
			name: "only_yes_criteria", form: form(plainYes), answers: []Answer{yes(plainYes, false)},
			want: ScoreResult{},
		},
		{
			name: "critical_zeroes_everything", form: form(req10, opt10, critYes),
			answers: []Answer{ans(req10, 10), ans(opt10, 10), withComment(yes(critYes, true), "seen")},
			want:    ScoreResult{ScoreRequired: percentOf(0), ScoreOptional: percentOf(0), SelectYesCount: 1, CriticalCount: 1},
		},
		{
			name: "critical_keeps_unset_optional", form: form(req10, opt10, critYes),
			answers: []Answer{ans(req10, 10), withComment(yes(critYes, true), "seen")},
			want:    ScoreResult{ScoreRequired: percentOf(0), SelectYesCount: 1, CriticalCount: 1},
		},
		{
			name: "critical_zeroes_points_as_percent", form: form(penalty, critYes),
			answers: []Answer{ans(penalty, -3), withComment(yes(critYes, true), "seen")},
			want:    ScoreResult{ScoreRequired: percentOf(0), SelectYesCount: 1, CriticalCount: 1},
		},
		{
			name: "critical_no_is_no_violation", form: form(req10, critYes), answers: []Answer{ans(req10, 10), yes(critYes, false)},
			want: ScoreResult{ScoreRequired: percentOf(100)},
		},
		{
			name: "weight_single_criterion_same_percent", form: form(weighted), answers: []Answer{ans(weighted, 5)},
			want: ScoreResult{ScoreRequired: percentOf(50)},
		},
		{
			// (4*1 + 3*1.5) / (10*1 + 10*1.5) = 8.5/25
			name: "weight_mixed", form: form(req10, weighted15), answers: []Answer{ans(req10, 4), ans(weighted15, 3)},
			want: ScoreResult{ScoreRequired: percentOf(34)},
		},
		{
			name: "na_drops_from_max", form: form(req10, naB), answers: []Answer{ans(req10, 10), na(naB)},
			want: ScoreResult{ScoreRequired: percentOf(100)},
		},
		{
			name: "na_on_critical_yes", form: form(req10, critYesNA), answers: []Answer{ans(req10, 10), na(critYesNA)},
			want: ScoreResult{ScoreRequired: percentOf(100)},
		},
		{
			name: "negative_percent_is_zero", form: form(neg5, pos5), answers: []Answer{ans(neg5, -5), ans(pos5, 0)},
			want: ScoreResult{ScoreRequired: percentOf(0)},
		},
		{
			name: "negative_enters_with_sign", form: form(neg5, pos5), answers: []Answer{ans(neg5, -2), ans(pos5, 5)},
			want: ScoreResult{ScoreRequired: percentOf(30)},
		},
		{
			name: "all_na_leaves_unset", form: form(naA, naB), answers: []Answer{na(naA), na(naB)},
			want: ScoreResult{},
		},
		{
			name: "zero_max_raw_sum", form: form(penalty), answers: []Answer{ans(penalty, -3)},
			want: ScoreResult{ScoreRequired: percentOf(-3), ScoreRequiredUnit: pts},
		},
		{
			name: "negative_max_raw_sum", form: form(negOptions), answers: []Answer{pick(negOptions, 1)},
			want: ScoreResult{ScoreRequired: percentOf(-2), ScoreRequiredUnit: pts},
		},
		{
			name: "negative_max_worse_answer_lower", form: form(negOptions), answers: []Answer{pick(negOptions, 0)},
			want: ScoreResult{ScoreRequired: percentOf(-4), ScoreRequiredUnit: pts},
		},
		{
			name: "score_and_choice", form: form(five, threeOptions), answers: []Answer{ans(five, 3), pick(threeOptions, 2)},
			want: ScoreResult{ScoreRequired: percentOf(75)},
		},
		{
			name: "grouped_criteria", form: groupedForm, answers: []Answer{ans(grouped, 5), ans(req10, 10)},
			want: ScoreResult{ScoreRequired: percentOf(75)},
		},
		{
			name: "empty_answer_is_not_answered", form: form(req10, opt10), answers: []Answer{ans(req10, 10), {CriterionID: opt10.ID}},
			want: ScoreResult{ScoreRequired: percentOf(100)},
		},
		{
			name: "comment_above_threshold_not_needed", form: form(threshold), answers: []Answer{ans(threshold, 6)},
			want: ScoreResult{ScoreRequired: percentOf(60)},
		},
		{
			name: "comment_at_threshold_given", form: form(threshold), answers: []Answer{withComment(ans(threshold, 5), "why")},
			want: ScoreResult{ScoreRequired: percentOf(50)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := percentByDefault(tt.want)

			got, err := Score(tt.form, tt.answers)
			require.NoError(t, err)
			assertScore(t, want.ScoreRequired, got.ScoreRequired, "required")
			assertScore(t, want.ScoreOptional, got.ScoreOptional, "optional")
			assert.Equal(t, want.ScoreRequiredUnit, got.ScoreRequiredUnit)
			assert.Equal(t, want.ScoreOptionalUnit, got.ScoreOptionalUnit)
			assert.Equal(t, want.SelectYesCount, got.SelectYesCount)
			assert.Equal(t, want.CriticalCount, got.CriticalCount)
		})
	}
}

func percentByDefault(r ScoreResult) ScoreResult {
	if r.ScoreRequired != nil && r.ScoreRequiredUnit == 0 {
		r.ScoreRequiredUnit = ScoreUnitPercent
	}

	if r.ScoreOptional != nil && r.ScoreOptionalUnit == 0 {
		r.ScoreOptionalUnit = ScoreUnitPercent
	}

	return r
}

func assertScore(t *testing.T, want, got *float64, kind string) {
	t.Helper()

	if want == nil {
		assert.Nil(t, got, kind)

		return
	}

	require.NotNil(t, got, kind)
	assert.InDelta(t, *want, *got, 1e-9, kind)
}

func TestScoreErrors(t *testing.T) {
	score5 := scoreCrit(true, 0, 5, 1)
	frac := scoreCrit(true, -2, 5, 1)
	choice := optionCrit(true, 0, 3)
	choice.Options[0].CommentRequired = true
	twin := optionCrit(true, 3, 3)
	twin.Options[1].CommentRequired = true
	plainYes := yesCrit(false)
	flaggedYes := yesCrit(false)
	flaggedYes.CommentRequired = true
	critYes := yesCrit(true)
	legacyYes := yesCrit(false)
	legacyYes.Required = true
	threshold := scoreCrit(true, 0, 10, 1)
	threshold.CommentRequired, threshold.CommentThreshold = true, ptr(int16(5))
	optional := scoreCrit(false, 0, 10, 1)

	tests := []struct {
		name    string
		form    *Scorecard
		answers []Answer
		wantID  string
	}{
		{name: "required_missing", form: form(score5, choice), answers: []Answer{ans(score5, 5)}, wantID: "audit.rating.required"},
		{name: "legacy_required_yes", form: form(legacyYes), wantID: "audit.rating.required"},
		{name: "above_scale", form: form(frac), answers: []Answer{ans(frac, 6)}, wantID: "audit.rating.answer_invalid"},
		{name: "below_scale", form: form(frac), answers: []Answer{ans(frac, -3)}, wantID: "audit.rating.answer_invalid"},
		{
			name: "option_of_another_criterion", form: form(choice),
			answers: []Answer{{CriterionID: choice.ID, OptionID: uuid.New()}}, wantID: "audit.rating.answer_invalid",
		},
		{name: "score_for_choice", form: form(choice), answers: []Answer{ans(choice, 3)}, wantID: "audit.rating.answer_kind"},
		{
			name: "option_for_score", form: form(score5),
			answers: []Answer{{CriterionID: score5.ID, OptionID: choice.Options[1].ID}}, wantID: "audit.rating.answer_kind",
		},
		{name: "yes_for_score", form: form(score5), answers: []Answer{yes(score5, true)}, wantID: "audit.rating.answer_kind"},
		{name: "score_for_yes", form: form(plainYes), answers: []Answer{ans(plainYes, 1)}, wantID: "audit.rating.answer_kind"},
		{name: "na_not_allowed", form: form(score5), answers: []Answer{na(score5)}, wantID: "audit.rating.na_not_allowed"},
		{
			name: "unknown_criterion", form: form(score5),
			answers: []Answer{ans(score5, 1), {CriterionID: uuid.New(), Score: ptr(float32(1))}}, wantID: "audit.rating.answer_unknown",
		},
		{
			name: "duplicate", form: form(score5), answers: []Answer{ans(score5, 1), ans(score5, 2)},
			wantID: "audit.rating.answer_duplicate",
		},
		{
			name: "comment_at_threshold", form: form(threshold), answers: []Answer{ans(threshold, 5)},
			wantID: "audit.rating.comment_required",
		},
		{
			name: "blank_comment_below_threshold", form: form(threshold), answers: []Answer{withComment(ans(threshold, 2), "  \t")},
			wantID: "audit.rating.comment_required",
		},
		{name: "option_comment", form: form(choice), answers: []Answer{pick(choice, 0)}, wantID: "audit.rating.comment_required"},
		{
			name: "equal_option_comment_decided_by_id", form: form(twin), answers: []Answer{pick(twin, 1)},
			wantID: "audit.rating.comment_required",
		},
		{name: "flagged_yes_comment", form: form(flaggedYes), answers: []Answer{yes(flaggedYes, true)}, wantID: "audit.rating.comment_required"},
		{name: "critical_yes_comment", form: form(critYes), answers: []Answer{yes(critYes, true)}, wantID: "audit.rating.comment_required"},
		{
			name: "comment_without_answer", form: form(optional), answers: []Answer{{CriterionID: optional.ID, Comment: "lonely"}},
			wantID: "audit.rating.comment_without_answer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Score(tt.form, tt.answers)
			requireRatingErr(t, err, tt.wantID)
		})
	}
}

// The store persists the score of a picked option or a yes answer that Score writes back.
func TestScoreWritesResolvedScore(t *testing.T) {
	c, y := optionCrit(true, 1, 2.5), yesCrit(false)
	answers := []Answer{pick(c, 1), yes(y, true)}

	_, err := Score(form(c, y), answers)
	require.NoError(t, err)
	require.NotNil(t, answers[0].Score)
	assert.InDelta(t, 2.5, *answers[0].Score, 1e-9)
	require.NotNil(t, answers[1].Score)
	assert.InDelta(t, 1, *answers[1].Score, 1e-9)
}

// Update rescores on the snapshot, so the items must round-trip through SnapshotContent.
func TestScorecardFromSnapshotRoundTrip(t *testing.T) {
	s := validScorecard()
	s.Items[0].Group.Criteria[0].AllowNA = true
	s.Items[0].Group.Criteria[0].Weight = 2.5
	s.Items[0].Group.Criteria[0].Description = "say hello"
	s.Items[0].Group.Criteria[0].CommentRequired, s.Items[0].Group.Criteria[0].CommentThreshold = true, ptr(int16(0))
	s.Items[1].Criterion.Options[0].CommentRequired = true
	s.Normalize()

	got, err := ScorecardFromSnapshot(s.SnapshotContent())
	require.NoError(t, err)
	assert.Equal(t, s.SnapshotContent(), got.SnapshotContent())
	assert.Equal(t, s.Items, got.Items)

	_, err = ScorecardFromSnapshot([]byte("{"))
	require.Error(t, err)
}

// The stored snapshot JSON has the shape and names of Scorecard.items in the API: one of score / choice / yes, with
// required and weight inside score and choice.
func TestSnapshotContentNames(t *testing.T) {
	s := validScorecard()
	s.Normalize()

	var doc map[string]any
	require.NoError(t, json.Unmarshal(s.SnapshotContent(), &doc))

	items := doc["items"].([]any)
	group := items[0].(map[string]any)["group"].(map[string]any)
	assert.Equal(t, "Greeting", group["name"])

	c := group["criteria"].([]any)[0].(map[string]any)
	assert.Equal(t, "Greeted the customer", c["text"])
	assert.NotContains(t, c, "type")
	assert.NotContains(t, c, "choice")
	assert.NotContains(t, c, "required")
	assert.Equal(t, map[string]any{"first": -2.0, "last": 5.0}, c["score"].(map[string]any)["scale"])
	assert.Equal(t, true, c["score"].(map[string]any)["required"])
	assert.Equal(t, 1.0, c["score"].(map[string]any)["weight"])

	choice := items[1].(map[string]any)["criterion"].(map[string]any)["choice"].(map[string]any)
	assert.Equal(t, "Bad", choice["options"].([]any)[0].(map[string]any)["name"])
	assert.Contains(t, choice["options"].([]any)[0].(map[string]any), "comment_required")
	assert.Contains(t, choice, "weight")

	yes := items[2].(map[string]any)["criterion"].(map[string]any)["yes"].(map[string]any)
	assert.Equal(t, map[string]any{"critical": true, "comment_required": true}, yes)
}

// Descriptive texts are in the snapshot (so the hash differs) but not in the structure (StructureEqual).
func TestContentHashCoversDescriptiveTexts(t *testing.T) {
	s := validScorecard()
	s.Normalize()

	next := s.Clone()
	next.Items[0].Group.Name = "Hello"

	assert.True(t, s.StructureEqual(&next))
	assert.NotEqual(t, s.ContentHash(), next.ContentHash())

	same := s.Clone()
	assert.Equal(t, s.ContentHash(), same.ContentHash())
}

// Merge replaces only the mask fields; an unchanged answer keeps its stamp, a changed or new one gets now and user.
func TestRatingMerge(t *testing.T) {
	c1, c2, c3 := uuid.New(), uuid.New(), uuid.New()
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := old.Add(time.Hour)

	base := func() *Rating {
		return &Rating{Comment: "old", Answers: []Answer{
			{CriterionID: c1, Score: ptr(float32(1)), UpdatedAt: old, UpdatedBy: 7},
			{CriterionID: c2, Score: ptr(float32(2)), UpdatedAt: old, UpdatedBy: 7},
		}}
	}
	in := &Rating{Comment: "new", Answers: []Answer{
		{CriterionID: c1, Score: ptr(float32(1))},
		{CriterionID: c2, Score: ptr(float32(3))},
		{CriterionID: c3, NA: true},
	}}

	r := base()
	require.NoError(t, r.Merge(in, []string{MaskRatingComment}, 9, now))
	assert.Equal(t, "new", r.Comment)
	assert.Equal(t, base().Answers, r.Answers)

	r = base()
	require.NoError(t, r.Merge(in, []string{MaskRatingAnswers}, 9, now))
	assert.Equal(t, "old", r.Comment)
	require.Len(t, r.Answers, 3)
	assert.Equal(t, old, r.Answers[0].UpdatedAt, "unchanged answer keeps its stamp")
	assert.Equal(t, int64(7), r.Answers[0].UpdatedBy)
	assert.Equal(t, now, r.Answers[1].UpdatedAt)
	assert.Equal(t, int64(9), r.Answers[1].UpdatedBy)
	assert.Equal(t, now, r.Answers[2].UpdatedAt)

	r = base()
	require.NoError(t, r.Merge(&Rating{}, MaskRatingAll, 9, now))
	assert.Empty(t, r.Comment)
	assert.Empty(t, r.Answers, "answers in the mask but not sent: all become not answered")
}

// An immutable field in the mask with the stored value is ignored; another value is refused.
func TestRatingMergeImmutable(t *testing.T) {
	tests := []struct {
		name   string
		in     *Rating
		mask   []string
		wantID string
	}{
		{name: "same_scorecard", in: &Rating{ScorecardID: 4, Comment: "new"}, mask: []string{MaskRatingScorecard, MaskRatingComment}},
		{name: "same_interaction", in: &Rating{InteractionID: "call-1", Comment: "new"}, mask: []string{MaskRatingInteraction, MaskRatingComment}},
		{name: "other_scorecard", in: &Rating{ScorecardID: 5}, mask: []string{MaskRatingComment, MaskRatingScorecard}, wantID: "audit.rating.mask_immutable"},
		{name: "scorecard_not_sent", in: &Rating{}, mask: []string{MaskRatingScorecard}, wantID: "audit.rating.mask_immutable"},
		{name: "other_interaction", in: &Rating{InteractionID: "call-2"}, mask: []string{MaskRatingInteraction}, wantID: "audit.rating.mask_immutable"},
		{name: "other_values_not_in_mask", in: &Rating{ScorecardID: 5, InteractionID: "call-2", Comment: "new"}, mask: []string{MaskRatingComment}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Rating{ScorecardID: 4, InteractionID: "call-1", Comment: "old"}

			err := r.Merge(tt.in, tt.mask, 9, time.Now())
			if tt.wantID != "" {
				assert.Equal(t, tt.wantID, errors.ID(err))
				assert.Equal(t, codes.InvalidArgument, errors.Code(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, &Rating{ScorecardID: 4, InteractionID: "call-1", Comment: "new"}, r)
		})
	}
}

func TestSameAnswers(t *testing.T) {
	c1, c2 := uuid.New(), uuid.New()
	a := []Answer{{CriterionID: c1, Score: ptr(float32(1))}, {CriterionID: c2, NA: true, UpdatedBy: 3}}

	assert.True(t, SameAnswers(a, []Answer{{CriterionID: c2, NA: true}, {CriterionID: c1, Score: ptr(float32(1))}}),
		"order and stamps do not matter")
	assert.False(t, SameAnswers(a, a[:1]))
	assert.False(t, SameAnswers(a, []Answer{{CriterionID: c1, Score: ptr(float32(2))}, a[1]}))
	assert.False(t, SameAnswers(a, []Answer{{CriterionID: c1, Score: ptr(float32(1)), Comment: "x"}, a[1]}))
	assert.True(t, SameAnswers(nil, []Answer{}))
	assert.False(t, SameAnswers(a, []Answer{a[0], a[0]}), "a repeated criterion is not the stored answers")

	opt, other := uuid.New(), uuid.New()
	stored := []Answer{{CriterionID: c1, OptionID: opt}, {CriterionID: c2, Yes: ptr(true)}}
	scored := []Answer{{CriterionID: c1, OptionID: opt, Score: ptr(float32(3))}, {CriterionID: c2, Yes: ptr(true), Score: ptr(float32(1))}}
	assert.True(t, SameAnswers(stored, scored), "the resolved score of a pick is not a change")
	assert.False(t, SameAnswers(stored, []Answer{{CriterionID: c1, OptionID: other}, stored[1]}))
	assert.False(t, SameAnswers(stored, []Answer{stored[0], {CriterionID: c2, Yes: ptr(false)}}))
}

// Sending the whole form back to change a comment leaves the stored answers as they are.
func TestRatingMergeDropsBlankAnswers(t *testing.T) {
	c1, c2, c3 := uuid.New(), uuid.New(), uuid.New()
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := []Answer{{CriterionID: c1, Score: ptr(float32(1)), UpdatedAt: old, UpdatedBy: 7}}

	r := &Rating{Answers: stored}
	require.NoError(t, r.Merge(&Rating{Answers: []Answer{{CriterionID: c1, Score: ptr(float32(1))}, {CriterionID: c2}, {CriterionID: c3, Comment: " "}}},
		MaskRatingAll, 9, old.Add(time.Hour)))
	assert.True(t, SameAnswers(stored, r.Answers))
	assert.Equal(t, stored, r.Answers, "stamps kept")

	r = &Rating{Answers: stored}
	require.NoError(t, r.Merge(&Rating{Answers: []Answer{stored[0], {CriterionID: c2, Comment: "lonely"}}}, MaskRatingAll, 9, old))
	assert.Len(t, r.Answers, 2, "a comment without an answer stays, so Score refuses it")
}
