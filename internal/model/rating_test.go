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

func na(c Criterion) Answer { return Answer{CriterionID: c.ID, NA: true} }

func requireRatingErr(t *testing.T, err error, wantID string) {
	t.Helper()
	require.Error(t, err)

	id, _ := errors.Lookup(err, errors.ErrKeyID)
	assert.Equal(t, wantID, id)

	code, _ := errors.Lookup(err, errors.ErrKeyCode)
	assert.Equal(t, codes.InvalidArgument, code)
}

func TestScoreRequiredMissing(t *testing.T) {
	a, b := scoreCrit(true, 0, 5, 1), optionCrit(true, 0, 3)
	_, err := Score(form(a, b), []Answer{ans(a, 5)})
	requireRatingErr(t, err, "audit.rating.required")
}

// An optional criterion without an answer is out of the sum and of the max.
func TestScoreOptionalMissingLeavesMax(t *testing.T) {
	req, answered, skipped := scoreCrit(true, 0, 10, 1), scoreCrit(false, 0, 10, 1), scoreCrit(false, 0, 10, 1)
	r, err := Score(form(req, answered, skipped), []Answer{ans(req, 5), ans(answered, 5)})
	require.NoError(t, err)
	assert.InDelta(t, 50, r.ScoreRequired, 1e-9)
	assert.InDelta(t, 50, r.ScoreOptional, 1e-9)
}

func TestScoreRequiredAndOptionalSplit(t *testing.T) {
	req, opt := scoreCrit(true, 0, 10, 1), scoreCrit(false, 0, 4, 1)
	r, err := Score(form(req, opt), []Answer{ans(req, 10), ans(opt, 1)})
	require.NoError(t, err)
	assert.InDelta(t, 100, r.ScoreRequired, 1e-9)
	assert.InDelta(t, 25, r.ScoreOptional, 1e-9)
}

// A Score answer must be inside [min,max]; fractions are allowed.
func TestScoreRange(t *testing.T) {
	c := scoreCrit(true, -2, 5, 1)

	_, err := Score(form(c), []Answer{ans(c, 6)})
	requireRatingErr(t, err, "audit.rating.answer_invalid")

	_, err = Score(form(c), []Answer{ans(c, -3)})
	requireRatingErr(t, err, "audit.rating.answer_invalid")

	r, err := Score(form(c), []Answer{ans(c, 2.5)})
	require.NoError(t, err)
	assert.InDelta(t, 50, r.ScoreRequired, 1e-9)
}

func TestScoreOptionMustMatchOption(t *testing.T) {
	c := optionCrit(true, -1, 2.5)

	_, err := Score(form(c), []Answer{ans(c, 1)})
	requireRatingErr(t, err, "audit.rating.answer_invalid")

	r, err := Score(form(c), []Answer{ans(c, 2.5)})
	require.NoError(t, err)
	assert.InDelta(t, 100, r.ScoreRequired, 1e-9)
}

func TestScoreYesOnlyZeroOrOne(t *testing.T) {
	y, base := yesCrit(false), scoreCrit(true, 0, 1, 1)
	_, err := Score(form(base, y), []Answer{ans(base, 1), ans(y, 2)})
	requireRatingErr(t, err, "audit.rating.answer_invalid")
}

func TestScoreYesCountsButNotScored(t *testing.T) {
	y, base := yesCrit(false), scoreCrit(true, 0, 10, 1)
	r, err := Score(form(base, y), []Answer{ans(base, 5), ans(y, 1)})
	require.NoError(t, err)
	assert.Equal(t, 1, r.SelectYesCount)
	assert.Equal(t, 0, r.CriticalCount)
	assert.InDelta(t, 50, r.ScoreRequired, 1e-9)
}

func TestScoreCriticalZeroesEverything(t *testing.T) {
	y, req, opt := yesCrit(true), scoreCrit(true, 0, 10, 1), scoreCrit(false, 0, 10, 1)
	r, err := Score(form(req, opt, y), []Answer{ans(req, 10), ans(opt, 10), {CriterionID: y.ID, Score: ptr(float32(1)), Comment: "seen"}})
	require.NoError(t, err)
	assert.Equal(t, 1, r.CriticalCount)
	assert.Equal(t, 1, r.SelectYesCount)
	assert.Zero(t, r.ScoreRequired)
	assert.Zero(t, r.ScoreOptional)
}

func TestScoreCriticalYesZeroIsNoViolation(t *testing.T) {
	y, req := yesCrit(true), scoreCrit(true, 0, 10, 1)
	r, err := Score(form(req, y), []Answer{ans(req, 10), ans(y, 0)})
	require.NoError(t, err)
	assert.Zero(t, r.CriticalCount)
	assert.InDelta(t, 100, r.ScoreRequired, 1e-9)
}

// Weight multiplies both the answer and the max, so one weighted criterion keeps its percent.
func TestScoreWeightSingleCriterionSamePercent(t *testing.T) {
	c := scoreCrit(true, 0, 10, 2)
	r, err := Score(form(c), []Answer{ans(c, 5)})
	require.NoError(t, err)
	assert.InDelta(t, 50, r.ScoreRequired, 1e-9)
}

// (4*1 + 3*1.5) / (10*1 + 10*1.5) = 8.5/25.
func TestScoreWeightMixed(t *testing.T) {
	a, b := scoreCrit(true, 0, 10, 1), scoreCrit(true, 0, 10, 1.5)
	r, err := Score(form(a, b), []Answer{ans(a, 4), ans(b, 3)})
	require.NoError(t, err)
	assert.InDelta(t, 34, r.ScoreRequired, 1e-9)
}

// N/A on a required criterion is a valid answer and leaves the criterion out of the max.
func TestScoreNADropsFromMax(t *testing.T) {
	a, b := scoreCrit(true, 0, 10, 1), scoreCrit(true, 0, 10, 1)
	b.AllowNA = true
	r, err := Score(form(a, b), []Answer{ans(a, 10), na(b)})
	require.NoError(t, err)
	assert.InDelta(t, 100, r.ScoreRequired, 1e-9)
}

func TestScoreNANotAllowed(t *testing.T) {
	c := scoreCrit(true, 0, 10, 1)
	_, err := Score(form(c), []Answer{na(c)})
	requireRatingErr(t, err, "audit.rating.na_not_allowed")
}

func TestScoreNAWithScoreRejected(t *testing.T) {
	c := scoreCrit(true, 0, 10, 1)
	c.AllowNA = true
	_, err := Score(form(c), []Answer{{CriterionID: c.ID, NA: true, Score: ptr(float32(1))}})
	requireRatingErr(t, err, "audit.rating.na_with_score")
}

func TestScoreNAOnCriticalYesIsNoViolation(t *testing.T) {
	y, req := yesCrit(true), scoreCrit(true, 0, 10, 1)
	y.AllowNA = true
	r, err := Score(form(req, y), []Answer{ans(req, 10), na(y)})
	require.NoError(t, err)
	assert.Zero(t, r.CriticalCount)
	assert.InDelta(t, 100, r.ScoreRequired, 1e-9)
}

// Negative scores enter the sum with their sign; a result below zero is 0%.
func TestScoreNegative(t *testing.T) {
	a, b := scoreCrit(true, -5, 5, 1), scoreCrit(true, 0, 5, 1)

	r, err := Score(form(a, b), []Answer{ans(a, -5), ans(b, 0)})
	require.NoError(t, err)
	assert.Zero(t, r.ScoreRequired, "penalties above the earned score: 0%, not -50%")

	r, err = Score(form(a, b), []Answer{ans(a, -2), ans(b, 5)})
	require.NoError(t, err)
	assert.InDelta(t, 30, r.ScoreRequired, 1e-9) // (-2 + 5) * 100 / 10
}

// Max == 0 (only penalty criteria) returns the raw sum, shown as points.
func TestScoreZeroMaxReturnsRawSum(t *testing.T) {
	a, b := scoreCrit(true, 0, 10, 1), scoreCrit(true, 0, 10, 1)
	a.AllowNA, b.AllowNA = true, true
	r, err := Score(form(a, b), []Answer{na(a), na(b)})
	require.NoError(t, err)
	assert.Zero(t, r.ScoreRequired)

	c := scoreCrit(true, -5, 0, 1) // max 0, negative answer -> raw sum
	r, err = Score(form(c), []Answer{ans(c, -3)})
	require.NoError(t, err)
	assert.InDelta(t, -3, r.ScoreRequired, 1e-9)
}

// A Choice criterion of a copied legacy form may have only negative options: its max is negative and still divides.
func TestScoreAllNegativeOptionsLegacy(t *testing.T) {
	c := optionCrit(true, -4, -2)
	r, err := Score(form(c), []Answer{ans(c, -2)})
	require.NoError(t, err)
	assert.InDelta(t, 100, r.ScoreRequired, 1e-9) // -2 * 100 / -2
}

// A required Yes of a copied legacy form must be answered too.
func TestScoreLegacyRequiredYesNeedsAnswer(t *testing.T) {
	y := yesCrit(false)
	y.Required = true
	_, err := Score(form(y), nil)
	requireRatingErr(t, err, "audit.rating.required")
}

func TestScoreUnknownAndDuplicateAnswer(t *testing.T) {
	c := scoreCrit(true, 0, 5, 1)

	_, err := Score(form(c), []Answer{ans(c, 1), {CriterionID: uuid.New(), Score: ptr(float32(1))}})
	requireRatingErr(t, err, "audit.rating.answer_unknown")

	_, err = Score(form(c), []Answer{ans(c, 1), ans(c, 2)})
	requireRatingErr(t, err, "audit.rating.answer_duplicate")
}

// Weight 1, no N/A: required 3 of 5 and 3 of 3 options.
func TestScoreScoreAndChoice(t *testing.T) {
	a, b := scoreCrit(true, 0, 5, 1), optionCrit(true, 0, 1, 3)
	r, err := Score(form(a, b), []Answer{ans(a, 3), ans(b, 3)})
	require.NoError(t, err)
	assert.InDelta(t, 75, r.ScoreRequired, 1e-9) // (3+3)*100/(5+3)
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

func TestScoreGroupedCriteria(t *testing.T) {
	a, b := scoreCrit(true, 0, 10, 1), scoreCrit(true, 0, 10, 1)
	f := &Scorecard{Items: []Item{{Group: &Group{ID: uuid.New(), Name: "g", Criteria: []Criterion{a}}}, {Criterion: &b}}}

	_, err := Score(f, []Answer{ans(b, 10)})
	requireRatingErr(t, err, "audit.rating.required")

	r, err := Score(f, []Answer{ans(a, 5), ans(b, 10)})
	require.NoError(t, err)
	assert.InDelta(t, 75, r.ScoreRequired, 1e-9)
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
	r.Merge(in, []string{MaskRatingComment}, 9, now)
	assert.Equal(t, "new", r.Comment)
	assert.Equal(t, base().Answers, r.Answers)

	r = base()
	r.Merge(in, []string{MaskRatingAnswers}, 9, now)
	assert.Equal(t, "old", r.Comment)
	require.Len(t, r.Answers, 3)
	assert.Equal(t, old, r.Answers[0].UpdatedAt, "unchanged answer keeps its stamp")
	assert.Equal(t, int64(7), r.Answers[0].UpdatedBy)
	assert.Equal(t, now, r.Answers[1].UpdatedAt)
	assert.Equal(t, int64(9), r.Answers[1].UpdatedBy)
	assert.Equal(t, now, r.Answers[2].UpdatedAt)

	r = base()
	r.Merge(&Rating{}, MaskRatingAll, 9, now)
	assert.Empty(t, r.Comment)
	assert.Empty(t, r.Answers, "answers in the mask but not sent: all become not answered")
}

func TestScoreCommentRequiredForScore(t *testing.T) {
	c := scoreCrit(true, 0, 10, 1)
	c.CommentRequired, c.CommentThreshold = true, new(int16(5))

	_, err := Score(form(c), []Answer{ans(c, 5)})
	requireRatingErr(t, err, "audit.rating.comment_required")

	_, err = Score(form(c), []Answer{{CriterionID: c.ID, Score: ptr(float32(2)), Comment: "  \t"}})
	requireRatingErr(t, err, "audit.rating.comment_required")

	_, err = Score(form(c), []Answer{ans(c, 6)})
	require.NoError(t, err, "above the threshold")

	_, err = Score(form(c), []Answer{{CriterionID: c.ID, Score: ptr(float32(5)), Comment: "why"}})
	require.NoError(t, err)

	// Without the flag the threshold means nothing.
	c.CommentRequired = false
	_, err = Score(form(c), []Answer{ans(c, 0)})
	require.NoError(t, err)
}

// Only the options marked comment_required ask for one.
func TestScoreCommentRequiredForOption(t *testing.T) {
	c := optionCrit(true, 0, 3)
	c.Options[0].CommentRequired = true

	_, err := Score(form(c), []Answer{ans(c, 0)})
	requireRatingErr(t, err, "audit.rating.comment_required")

	_, err = Score(form(c), []Answer{ans(c, 3)})
	require.NoError(t, err)
}

// "Yes" needs a comment when the criterion asks for one (a critical criterion always does); "No" and N/A never do.
func TestScoreCommentRequiredForYes(t *testing.T) {
	flagged := yesCrit(false)
	flagged.CommentRequired = true
	critical := yesCrit(true)

	for _, c := range []Criterion{flagged, critical} {
		_, err := Score(form(c), []Answer{ans(c, 1)})
		requireRatingErr(t, err, "audit.rating.comment_required")

		_, err = Score(form(c), []Answer{ans(c, 0)})
		require.NoError(t, err)

		_, err = Score(form(c), []Answer{{CriterionID: c.ID, Score: ptr(float32(1)), Comment: "seen"}})
		require.NoError(t, err)
	}

	critical.AllowNA = true
	_, err := Score(form(critical), []Answer{na(critical)})
	require.NoError(t, err)
}

// A comment without an answer is refused, not dropped.
func TestScoreCommentWithoutAnswerRefused(t *testing.T) {
	c := scoreCrit(false, 0, 10, 1)

	_, err := Score(form(c), []Answer{{CriterionID: c.ID, Comment: "lonely"}})
	requireRatingErr(t, err, "audit.rating.comment_without_answer")

	_, err = Score(form(c), []Answer{{CriterionID: c.ID}})
	require.NoError(t, err, "an empty entry is just 'not answered'")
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
}
