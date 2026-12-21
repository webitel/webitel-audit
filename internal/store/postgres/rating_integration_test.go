//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

func testRatingStore() *RatingStore { return NewRatingStore(testPM) }

func f32(v float32) *float32 { return &v }

// rateInput answers the Score criterion (the first of sample) with score; the Choice criterion stays unanswered.
func rateInput(f fixture, sc *model.ScorecardView, score float32) *model.Rating {
	return &model.Rating{
		ScorecardID: sc.ID, InteractionID: uuid.NewString(), CreatedBy: f.owner, Comment: "ok",
		// The sample Score criterion asks for a comment at 2 or below.
		Answers: []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(score), Comment: "why"}},
	}
}

func value(t *testing.T, p *float64) float64 {
	t.Helper()
	require.NotNil(t, p)

	return *p
}

func requireCode(t *testing.T, err error, id string, code codes.Code) {
	t.Helper()
	require.Error(t, err)

	got, _ := errors.Lookup(err, errors.ErrKeyID)
	assert.Equal(t, id, got)
	assert.Equal(t, code, errors.Code(err))
}

func exec(t *testing.T, sql string, args ...any) {
	t.Helper()

	db, err := testPM.Primary()
	require.NoError(t, err)

	_, err = db.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

// Create freezes the snapshot, locks the structure (editable=false) and scores the answers: 4*1.5 of 5*1.5.
func TestRatingCreateSnapshotAndScore(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Rated")
	ctx := t.Context()

	out, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 4), nil)
	require.NoError(t, err)

	assert.InDelta(t, 80, value(t, out.ScoreRequired), 1e-9)
	assert.Equal(t, model.ScoreUnitPercent, out.ScoreRequiredUnit)
	// The optional Choice criterion is not answered: its maximum is 0, so the sum is in points.
	assert.InDelta(t, 0, value(t, out.ScoreOptional), 1e-9)
	assert.Equal(t, model.ScoreUnitPoints, out.ScoreOptionalUnit)
	assert.Equal(t, "Rated", out.Scorecard.Name)
	assert.Nil(t, out.RatedUser, "a new rating names no agent")
	require.Len(t, out.Answers, 1)
	require.NotNil(t, out.Snapshot)
	assert.Equal(t, sc.SnapshotContent(), out.Snapshot.SnapshotContent())

	got, err := newStore().Read(ctx, f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.False(t, got.Editable)

	// A second rating with the same content reuses the snapshot and does not write its row again.
	xmin := func(id int64) string {
		db, err := testPM.Primary()
		require.NoError(t, err)

		var v string
		require.NoError(t, db.QueryRow(ctx, `SELECT xmin::text FROM audit.scorecard_snapshot WHERE id = $1`, id).Scan(&v))

		return v
	}
	before := xmin(out.SnapshotID)

	second, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 5), nil)
	require.NoError(t, err)
	assert.Equal(t, out.SnapshotID, second.SnapshotID)
	assert.Equal(t, before, xmin(out.SnapshotID), "the snapshot row is not rewritten")

	// A descriptive edit (allowed on a not editable form) is new content: the next rating gets a new snapshot.
	_, err = newStore().Patch(ctx, f.dc, sc.ID, nil, func(s *model.Scorecard, _ bool) error {
		crit(s, 0).Description = "how, in detail"

		return nil
	})
	require.NoError(t, err)

	third, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 5), nil)
	require.NoError(t, err)
	assert.NotEqual(t, out.SnapshotID, third.SnapshotID)
	assert.Equal(t, "how, in detail", crit(third.Snapshot, 0).Description)
	assert.Equal(t, 2, countRows(t, "audit.scorecard_snapshot", sc.ID))
}

// One rating per interaction id in a domain; another domain may rate the same id.
func TestRatingCreateDuplicate(t *testing.T) {
	f, other := newFixture(t), newFixture(t)
	sc, otherSC := create(t, f, "Dup"), create(t, other, "Dup")
	ctx := t.Context()

	in := rateInput(f, sc, 3)

	_, err := testRatingStore().Create(ctx, f.dc, in, nil)
	require.NoError(t, err)

	_, err = testRatingStore().Create(ctx, f.dc, in, nil)
	requireCode(t, err, "audit.rating.already_rated", codes.AlreadyExists)

	theirs := rateInput(other, otherSC, 3)
	theirs.InteractionID = in.InteractionID
	_, err = testRatingStore().Create(ctx, other.dc, theirs, nil)
	require.NoError(t, err)
}

// A user who may not read the scorecard cannot rate with it, and the scorecard stays editable.
func TestRatingCreateNeedsScorecardReadAccess(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Private")
	ctx := t.Context()

	_, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), &store.RBAC{Roles: []int64{f.other}})
	requireCode(t, err, "audit.scorecard.not_found", codes.NotFound)

	got, err := newStore().Read(ctx, f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.True(t, got.Editable)

	_, err = testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), &store.RBAC{Roles: []int64{f.other, f.role}})
	require.NoError(t, err, "the role holds the read bit of the scorecard")
}

// A picked option is stored with its id and the score of the snapshot option.
func TestRatingCreateStoresOption(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Options")
	ctx := t.Context()

	in := rateInput(f, sc, 4)
	good := crit(sc, 1).Options[0]
	in.Answers = append(in.Answers, model.Answer{CriterionID: crit(sc, 1).ID, OptionID: good.ID})

	out, err := testRatingStore().Create(ctx, f.dc, in, nil)
	require.NoError(t, err)
	assert.InDelta(t, 100, value(t, out.ScoreOptional), 1e-9)
	assert.Equal(t, model.ScoreUnitPercent, out.ScoreOptionalUnit)

	db, err := testPM.Primary()
	require.NoError(t, err)

	var (
		optionID uuid.UUID
		score    float32
	)
	require.NoError(t, db.QueryRow(ctx, `SELECT option_id, score FROM audit.rating_answer WHERE rating_id = $1 AND criterion_id = $2`,
		out.ID, crit(sc, 1).ID).Scan(&optionID, &score))
	assert.Equal(t, good.ID, optionID)
	assert.InDelta(t, 2, score, 1e-9)

	got, err := testRatingStore().Get(ctx, f.dc, out.ID, nil, nil)
	require.NoError(t, err)
	require.Len(t, got.Answers, 2)

	for _, a := range got.Answers {
		if a.CriterionID == crit(sc, 1).ID {
			assert.Equal(t, good.ID, a.OptionID)
			assert.Nil(t, a.Score, "a pick reads back as the pick")
		}
	}

	// Get returns only the fields asked for.
	got, err = testRatingStore().Get(ctx, f.dc, out.ID, []string{"id"}, nil)
	require.NoError(t, err)
	assert.Empty(t, got.Answers)
	assert.Nil(t, got.Snapshot)
}

func TestRatingCreateRejectsDisabled(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Off")

	exec(t, `UPDATE audit.scorecard SET enabled = false WHERE id = $1`, sc.ID)

	_, err := testRatingStore().Create(t.Context(), f.dc, rateInput(f, sc, 3), nil)
	requireCode(t, err, "audit.rating.scorecard_unavailable", codes.FailedPrecondition)
}

// A failed score must leave neither a snapshot flag nor a rating behind (one transaction).
func TestRatingCreateInvalidAnswerRollsBack(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Rollback")

	_, err := testRatingStore().Create(t.Context(), f.dc, rateInput(f, sc, 99), nil)
	requireCode(t, err, "audit.rating.answer_invalid", codes.InvalidArgument)

	got, err := newStore().Read(t.Context(), f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.True(t, got.Editable)
}

// A later edit of the scorecard changes neither the stored score nor the recalculation on Update.
func TestRatingKeepsSnapshotAfterScorecardEdit(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Frozen")
	ctx := t.Context()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 4), nil)
	require.NoError(t, err)

	edited := sc.Clone()
	crit(&edited, 0).Max = 10
	_, err = update(ctx, newStore(), f.dc, &edited, nil)
	require.NoError(t, err)

	got, err := testRatingStore().Get(ctx, f.dc, rated.ID, nil, nil)
	require.NoError(t, err)
	assert.InDelta(t, 80, value(t, got.ScoreRequired), 1e-9)
	assert.Equal(t, int16(5), crit(got.Snapshot, 0).Max)

	updated, err := testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(5), UpdatedAt: time.Now(), UpdatedBy: f.owner}}
		r.UpdatedBy = f.owner
		r.Comment = "changed"

		return nil
	})
	require.NoError(t, err)
	assert.InDelta(t, 100, value(t, updated.ScoreRequired), 1e-9) // 5 of the snapshot max 5, not of the live max 10
	assert.Equal(t, "changed", updated.Comment)
	require.Len(t, updated.Answers, 1)
	assert.Equal(t, &model.Lookup{ID: f.owner, Name: "Owner"}, updated.AnswerUpdaters[f.owner])
}

func TestRatingDeleteKeepsScorecardLocked(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Del")
	ctx := t.Context()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 2), nil)
	require.NoError(t, err)

	deleted, err := testRatingStore().Delete(ctx, f.dc, rated.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, rated.ID, deleted.ID)

	_, err = testRatingStore().Get(ctx, f.dc, rated.ID, nil, nil)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	got, err := newStore().Read(ctx, f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.False(t, got.Editable)
}

// Every query is limited to the domain.
func TestRatingDomainIsolation(t *testing.T) {
	f, other := newFixture(t), newFixture(t)
	sc := create(t, f, "Mine")

	rated, err := testRatingStore().Create(t.Context(), f.dc, rateInput(f, sc, 2), nil)
	require.NoError(t, err)

	_, err = testRatingStore().Get(t.Context(), other.dc, rated.ID, nil, nil)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	_, err = testRatingStore().Delete(t.Context(), other.dc, rated.ID, nil)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)
}

// The author is the grantor of the default ACL of class "rating" that gives the role the bit.
func TestRatingAuthorFilter(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Author")
	ctx := t.Context()

	classID := f.owner + 100
	exec(t, `UPDATE directory.wbt_auth SET can_login = true WHERE id = $1`, f.owner)
	exec(t, `INSERT INTO directory.wbt_class (id, dc, name) VALUES ($1, $2, 'rating')`, classID, f.dc)
	exec(t, `INSERT INTO directory.wbt_default_acl (object, grantor, subject, access) VALUES ($1, $2, $3, $4)`,
		classID, f.owner, f.role, store.AccessRead)

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), nil)
	require.NoError(t, err)

	got, err := testRatingStore().Get(ctx, f.dc, rated.ID, nil, &store.AuthorFilter{Roles: []int64{f.role}})
	require.NoError(t, err)
	assert.Equal(t, rated.ID, got.ID)

	_, err = testRatingStore().Get(ctx, f.dc, rated.ID, nil, &store.AuthorFilter{Roles: []int64{f.role + 1}})
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	items, _, err := testRatingStore().List(ctx, f.dc, &model.RatingSearch{}, &store.AuthorFilter{Roles: []int64{f.role + 1}})
	require.NoError(t, err)
	assert.Empty(t, items)

	// The role holds only the read bit: Update and Delete need their own.
	_, err = testRatingStore().Delete(ctx, f.dc, rated.ID, &store.AuthorFilter{Roles: []int64{f.role}})
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)
}

// The author reaches their own rating without any default ACL; another user's rating stays hidden.
func TestRatingAuthorSeesOwn(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Own")
	ctx := t.Context()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), nil)
	require.NoError(t, err)

	own := &store.AuthorFilter{UserID: f.owner, Roles: []int64{f.owner}}
	stranger := &store.AuthorFilter{UserID: f.other, Roles: []int64{f.other}}

	got, err := testRatingStore().Get(ctx, f.dc, rated.ID, nil, own)
	require.NoError(t, err)
	assert.Equal(t, rated.ID, got.ID)

	items, _, err := testRatingStore().List(ctx, f.dc, &model.RatingSearch{}, own)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, rated.ID, items[0].ID)

	_, err = testRatingStore().Get(ctx, f.dc, rated.ID, nil, stranger)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	items, _, err = testRatingStore().List(ctx, f.dc, &model.RatingSearch{}, stranger)
	require.NoError(t, err)
	assert.Empty(t, items)

	_, err = testRatingStore().Update(ctx, f.dc, rated.ID, stranger, func(r *model.Rating) error { return nil })
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	_, err = testRatingStore().Delete(ctx, f.dc, rated.ID, stranger)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	updated, err := testRatingStore().Update(ctx, f.dc, rated.ID, own, func(r *model.Rating) error {
		r.Comment = "mine"

		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "mine", updated.Comment)

	_, err = testRatingStore().Delete(ctx, f.dc, rated.ID, own)
	require.NoError(t, err)
}

func TestRatingSearchFilters(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Search")
	ctx := t.Context()

	a, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 1), nil)
	require.NoError(t, err)

	in := rateInput(f, sc, 5)
	in.Comment = "Great call"
	b, err := testRatingStore().Create(ctx, f.dc, in, nil)
	require.NoError(t, err)

	search := func(p model.RatingSearch) []int64 {
		items, _, err := testRatingStore().List(ctx, f.dc, &p, nil)
		require.NoError(t, err)

		out := make([]int64, 0, len(items))
		for _, it := range items {
			out = append(out, it.ID)
		}

		return out
	}

	assert.Equal(t, []int64{a.ID, b.ID}, search(model.RatingSearch{}))
	assert.Equal(t, []int64{b.ID, a.ID}, search(model.RatingSearch{Sort: "-id"}))
	assert.Equal(t, []int64{b.ID}, search(model.RatingSearch{Q: "great*"}))
	assert.Equal(t, []int64{a.ID}, search(model.RatingSearch{InteractionIDs: []string{a.InteractionID}}))
	assert.Equal(t, []int64{a.ID, b.ID}, search(model.RatingSearch{ScorecardIDs: []int64{int64(sc.ID)}}))
	assert.Empty(t, search(model.RatingSearch{RatedUserIDs: []int64{f.other}}), "new ratings name no agent")

	// A copied rating names its agent.
	exec(t, `UPDATE audit.rating SET rated_user_id = $2 WHERE id = $1`, a.ID, f.other)
	assert.Equal(t, []int64{a.ID}, search(model.RatingSearch{RatedUserIDs: []int64{f.other}}))

	// from is inclusive, to exclusive.
	assert.Equal(t, []int64{b.ID}, search(model.RatingSearch{CreatedAtFrom: b.CreatedAt}))
	assert.Equal(t, []int64{a.ID}, search(model.RatingSearch{CreatedAtTo: b.CreatedAt}))
	assert.Empty(t, search(model.RatingSearch{CreatedAtFrom: time.Now().Add(time.Hour)}))

	// Default fields leave answers and criteria out.
	items, _, err := testRatingStore().List(ctx, f.dc, &model.RatingSearch{IDs: []int64{a.ID}}, nil)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Empty(t, items[0].Answers)
	assert.Nil(t, items[0].Snapshot)
}

// The DB keeps the answer states even if the code does not.
func TestRatingConstraints(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Checks")
	rated, err := testRatingStore().Create(t.Context(), f.dc, rateInput(f, sc, 1), nil)
	require.NoError(t, err)

	db, err := testPM.Primary()
	require.NoError(t, err)

	tests := []struct {
		name    string
		values  string
		wantErr bool
	}{
		{name: "score", values: "1, NULL, NULL, false"},
		{name: "option", values: "2, gen_random_uuid(), NULL, false"},
		{name: "yes", values: "1, NULL, true, false"},
		{name: "na", values: "NULL, NULL, NULL, true"},
		{name: "na_with_score", values: "1, NULL, NULL, true", wantErr: true},
		{name: "na_with_option", values: "NULL, gen_random_uuid(), NULL, true", wantErr: true},
		{name: "na_with_yes", values: "NULL, NULL, false, true", wantErr: true},
		{name: "no_score", values: "NULL, gen_random_uuid(), NULL, false", wantErr: true},
		{name: "option_and_yes", values: "1, gen_random_uuid(), true, false", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := db.Exec(t.Context(), `INSERT INTO audit.rating_answer (rating_id, criterion_id, score, option_id, yes, na)
				VALUES ($1, gen_random_uuid(), `+tt.values+`)`, rated.ID)
			if tt.wantErr {
				require.ErrorContains(t, err, "rating_answer_state_check")

				return
			}

			require.NoError(t, err)
		})
	}
}

// The store, not the caller, owns the score: Update recomputes it on the rating's snapshot after mutate.
func TestRatingUpdateRecomputesScore(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Recompute")
	ctx := t.Context()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 4), nil)
	require.NoError(t, err)

	// mutate changes the answer and leaves the old score in place.
	got, err := testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(5)}}

		return nil
	})
	require.NoError(t, err)
	assert.InDelta(t, 100, value(t, got.ScoreRequired), 1e-9)

	// An answer the snapshot does not accept fails and keeps the stored rating.
	_, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(99)}}

		return nil
	})
	requireCode(t, err, "audit.rating.answer_invalid", codes.InvalidArgument)

	again, err := testRatingStore().Get(ctx, f.dc, rated.ID, nil, nil)
	require.NoError(t, err)
	assert.InDelta(t, 100, value(t, again.ScoreRequired), 1e-9)

	// A comment-only change neither checks nor rescores the answers: a copied score stays as stored.
	exec(t, `UPDATE audit.rating SET score_required = 42 WHERE id = $1`, rated.ID)

	got, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Comment = "only the comment"

		return nil
	})
	require.NoError(t, err)
	assert.InDelta(t, 42, value(t, got.ScoreRequired), 1e-9)
	assert.Equal(t, "only the comment", got.Comment)
}

// Update rewrites only the answers that changed and deletes the rows of answers that were dropped.
func TestRatingUpdateWritesChangedAnswersOnly(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Answers")
	ctx := t.Context()

	in := rateInput(f, sc, 4)
	in.Answers = append(in.Answers, model.Answer{CriterionID: crit(sc, 1).ID, OptionID: crit(sc, 1).Options[0].ID})

	rated, err := testRatingStore().Create(ctx, f.dc, in, nil)
	require.NoError(t, err)

	db, err := testPM.Primary()
	require.NoError(t, err)

	xmin := func(c uuid.UUID) string {
		var v string
		require.NoError(t, db.QueryRow(ctx, `SELECT xmin::text FROM audit.rating_answer WHERE rating_id = $1 AND criterion_id = $2`,
			rated.ID, c).Scan(&v))

		return v
	}
	scoreRow := xmin(crit(sc, 0).ID)

	got, err := testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{
			{CriterionID: crit(sc, 0).ID, Score: f32(4), Comment: "why"},
			{CriterionID: crit(sc, 1).ID, OptionID: crit(sc, 1).Options[1].ID, Comment: "rude"},
		}

		return nil
	})
	require.NoError(t, err)
	require.Len(t, got.Answers, 2)
	assert.Equal(t, scoreRow, xmin(crit(sc, 0).ID), "the unchanged answer row is not rewritten")

	optionRow := xmin(crit(sc, 1).ID)
	_, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{
			{CriterionID: crit(sc, 0).ID, Score: f32(4), Comment: "because"},
			{CriterionID: crit(sc, 1).ID, OptionID: crit(sc, 1).Options[1].ID, Comment: "rude"},
		}

		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, optionRow, xmin(crit(sc, 1).ID), "an unchanged pick is not rewritten for its resolved score")

	_, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{got.Answers[0], got.Answers[0]}

		return nil
	})
	requireCode(t, err, "audit.rating.answer_duplicate", codes.InvalidArgument)

	got, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(4), Comment: "why"}}

		return nil
	})
	require.NoError(t, err)
	require.Len(t, got.Answers, 1)
	assert.Equal(t, crit(sc, 0).ID, got.Answers[0].CriterionID)

	// Dropping the required answer is refused.
	_, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = nil

		return nil
	})
	requireCode(t, err, "audit.rating.required", codes.InvalidArgument)
}

// A rating of a deleted author (created_by SET NULL) or rated user (no FK) still reads.
func TestRatingReadsWithoutAuthor(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "No author")
	ctx := t.Context()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), nil)
	require.NoError(t, err)

	gone := f.other + 1_000_000
	exec(t, `UPDATE audit.rating SET created_by = NULL, rated_user_id = $2 WHERE id = $1`, rated.ID, gone)

	got, err := testRatingStore().Get(ctx, f.dc, rated.ID, nil, nil)
	require.NoError(t, err)
	assert.Zero(t, got.CreatedBy)
	assert.Equal(t, &model.Lookup{ID: gone}, got.RatedUser, "a deleted rated user keeps the id")
}

// A scorecard with ratings cannot be deleted even when editable was left true: the FK refuses.
func TestRatingBlocksScorecardDelete(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Has ratings")
	ctx := t.Context()

	_, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), nil)
	require.NoError(t, err)

	exec(t, `UPDATE audit.scorecard SET editable = true WHERE id = $1`, sc.ID)

	err = newStore().Delete(ctx, f.dc, sc.ID, nil)
	requireCode(t, err, "store.pg.foreign_key", codes.FailedPrecondition)
}

// Update goes through the author filter with its own bit.
func TestRatingUpdateAuthorFilter(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Author update")
	ctx := t.Context()

	classID := f.owner + 100
	exec(t, `UPDATE directory.wbt_auth SET can_login = true WHERE id = $1`, f.owner)
	exec(t, `INSERT INTO directory.wbt_class (id, dc, name) VALUES ($1, $2, 'rating')`, classID, f.dc)
	exec(t, `INSERT INTO directory.wbt_default_acl (object, grantor, subject, access) VALUES ($1, $2, $3, $4)`,
		classID, f.owner, f.role, store.AccessRead|store.AccessUpdate)

	first, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), nil)
	require.NoError(t, err)

	second, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3), nil)
	require.NoError(t, err)

	same := func(r *model.Rating) error {
		r.Comment = "edited"

		return nil
	}
	allowed, denied := &store.AuthorFilter{Roles: []int64{f.role}}, &store.AuthorFilter{Roles: []int64{f.role + 1}}

	for _, id := range []int64{first.ID, second.ID} {
		got, err := testRatingStore().Update(ctx, f.dc, id, allowed, same)
		require.NoError(t, err)
		assert.Equal(t, "edited", got.Comment)

		_, err = testRatingStore().Update(ctx, f.dc, id, denied, same)
		requireCode(t, err, "audit.rating.not_found", codes.NotFound)
	}
}

// Create takes the scorecard row lock, so a rating made while a save of the scorecard is in flight is scored and
// frozen against the saved form, never against the one it started with.
func TestRatingCreateWaitsForScorecardSave(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Save race")
	ctx := t.Context()

	db, err := testPM.Primary()
	require.NoError(t, err)

	saver, err := db.Begin(ctx)
	require.NoError(t, err)

	defer func() { _ = saver.Rollback(ctx) }()

	// A save in flight: the scorecard row is locked and the scale of the Score criterion is already widened.
	_, err = saver.Exec(ctx, `SELECT 1 FROM audit.scorecard WHERE id = $1 FOR UPDATE`, sc.ID)
	require.NoError(t, err)
	_, err = saver.Exec(ctx, `UPDATE audit.scorecard_criterion SET max_score = 10 WHERE id = $1`, crit(sc, 0).ID)
	require.NoError(t, err)

	type result struct {
		out *model.RatingView
		err error
	}

	done := make(chan result, 1)

	go func() {
		// 8 is outside the old scale 0..5 and inside the saved one 0..10.
		out, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 8), nil)
		done <- result{out, err}
	}()

	require.True(t, waitForLockWaiters(t, 1, "audit.scorecard"))
	require.NoError(t, saver.Commit(ctx))

	res := <-done
	require.NoError(t, res.err)
	assert.Equal(t, int16(10), crit(res.out.Snapshot, 0).Max, "the snapshot is the saved form")
	assert.InDelta(t, 80, value(t, res.out.ScoreRequired), 1e-9) // 8 of 10
}
