//go:build integration

package postgres

import (
	"context"
	"fmt"
	"strconv"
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
		ScorecardID: sc.ID, InteractionType: model.InteractionTypeCall, InteractionID: uuid.New(),
		InteractionParentID: uuid.New(), InteractionCreatedAt: time.Now(), RatedUserID: f.other, CreatedBy: f.owner,
		Comment: "ok",
		// The sample Score criterion asks for a comment at 2 or below.
		Answers: []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(score), Comment: "why"}},
	}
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

	_, err = db.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

// Create freezes the snapshot, locks the structure (editable=false) and scores the answers: 4*1.5 of 5*1.5.
func TestRatingCreateSnapshotAndScore(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Rated")
	ctx := context.Background()

	out, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 4))
	require.NoError(t, err)

	assert.InDelta(t, 80, out.ScoreRequired, 1e-9)
	assert.InDelta(t, 0, out.ScoreOptional, 1e-9)
	assert.Equal(t, "Rated", out.Scorecard.Name)
	assert.Equal(t, &model.Lookup{ID: f.other}, out.RatedUser)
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

	second, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 5))
	require.NoError(t, err)
	assert.Equal(t, out.SnapshotID, second.SnapshotID)
	assert.Equal(t, before, xmin(out.SnapshotID), "the snapshot row is not rewritten")

	// A descriptive edit (allowed on a not editable form) is new content: the next rating gets a new snapshot.
	_, err = newStore().Patch(ctx, f.dc, sc.ID, nil, func(s *model.Scorecard, _ bool) error {
		crit(s, 0).Description = "how, in detail"

		return nil
	})
	require.NoError(t, err)

	third, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 5))
	require.NoError(t, err)
	assert.NotEqual(t, out.SnapshotID, third.SnapshotID)
	assert.Equal(t, "how, in detail", crit(third.Snapshot, 0).Description)
	assert.Equal(t, 2, countRows(t, "audit.scorecard_snapshot", sc.ID))
}

// One rating per call leg and per chat period; a transferred call once per operator, a chat once per period.
func TestRatingCreateDuplicate(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Dup")
	ctx := context.Background()

	exec(t, `UPDATE audit.scorecard SET types = '{1,2}' WHERE id = $1`, sc.ID)
	in := rateInput(f, sc, 3)

	_, err := testRatingStore().Create(ctx, f.dc, in)
	require.NoError(t, err)

	_, err = testRatingStore().Create(ctx, f.dc, in)
	requireCode(t, err, "audit.rating.already_rated", codes.AlreadyExists)

	// Another leg of the same root call with the same operator.
	leg := *in
	leg.InteractionID = uuid.New()
	_, err = testRatingStore().Create(ctx, f.dc, &leg)
	requireCode(t, err, "audit.rating.already_rated", codes.AlreadyExists)

	// Another leg with another operator.
	leg.RatedUserID = f.owner
	_, err = testRatingStore().Create(ctx, f.dc, &leg)
	require.NoError(t, err)

	// Two periods of one operator in one thread are rated each.
	for range 2 {
		period := *in
		period.InteractionType, period.InteractionID, period.InteractionParentID = model.InteractionTypeChat, uuid.New(), uuid.Nil
		_, err = testRatingStore().Create(ctx, f.dc, &period)
		require.NoError(t, err)
	}
}

func TestRatingCreateRejectsDisabled(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Off")

	exec(t, `UPDATE audit.scorecard SET enabled = false WHERE id = $1`, sc.ID)

	_, err := testRatingStore().Create(context.Background(), f.dc, rateInput(f, sc, 3))
	requireCode(t, err, "audit.rating.scorecard_unavailable", codes.FailedPrecondition)
}

func TestRatingCreateRejectsOtherInteractionType(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Chats only")

	exec(t, `UPDATE audit.scorecard SET types = '{2}' WHERE id = $1`, sc.ID)

	_, err := testRatingStore().Create(context.Background(), f.dc, rateInput(f, sc, 3))
	requireCode(t, err, "audit.rating.scorecard_type", codes.FailedPrecondition)
}

// A failed score must leave neither a snapshot flag nor a rating behind (one transaction).
func TestRatingCreateInvalidAnswerRollsBack(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Rollback")

	_, err := testRatingStore().Create(context.Background(), f.dc, rateInput(f, sc, 99))
	requireCode(t, err, "audit.rating.answer_invalid", codes.InvalidArgument)

	got, err := newStore().Read(context.Background(), f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.True(t, got.Editable)
}

// A later edit of the scorecard changes neither the stored score nor the recalculation on Update.
func TestRatingKeepsSnapshotAfterScorecardEdit(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Frozen")
	ctx := context.Background()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 4))
	require.NoError(t, err)

	edited := sc.Clone()
	crit(&edited, 0).Max = 10
	_, err = update(ctx, newStore(), f.dc, &edited, nil)
	require.NoError(t, err)

	got, err := testRatingStore().Read(ctx, f.dc, rated.ID, nil)
	require.NoError(t, err)
	assert.InDelta(t, 80, got.ScoreRequired, 1e-9)
	assert.Equal(t, int16(5), crit(got.Snapshot, 0).Max)

	updated, err := testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(5), UpdatedAt: time.Now(), UpdatedBy: f.owner}}
		r.UpdatedBy = f.owner
		r.Comment = "changed"

		return nil
	})
	require.NoError(t, err)
	assert.InDelta(t, 100, updated.ScoreRequired, 1e-9) // 5 of the snapshot max 5, not of the live max 10
	assert.Equal(t, "changed", updated.Comment)
	require.Len(t, updated.Answers, 1)
	assert.Equal(t, &model.Lookup{ID: f.owner, Name: "Owner"}, updated.AnswerUpdaters[f.owner])
}

func TestRatingDeleteKeepsScorecardLocked(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Del")
	ctx := context.Background()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 2))
	require.NoError(t, err)

	deleted, err := testRatingStore().Delete(ctx, f.dc, rated.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, rated.ID, deleted.ID)

	_, err = testRatingStore().Read(ctx, f.dc, rated.ID, nil)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	got, err := newStore().Read(ctx, f.dc, sc.ID, nil)
	require.NoError(t, err)
	assert.False(t, got.Editable)
}

// Every query is limited to the domain.
func TestRatingDomainIsolation(t *testing.T) {
	f, other := newFixture(t), newFixture(t)
	sc := create(t, f, "Mine")

	rated, err := testRatingStore().Create(context.Background(), f.dc, rateInput(f, sc, 2))
	require.NoError(t, err)

	_, err = testRatingStore().Read(context.Background(), other.dc, rated.ID, nil)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	_, err = testRatingStore().Delete(context.Background(), other.dc, rated.ID, nil)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)
}

// The author is the grantor of the default ACL of class "rating" that gives the role the bit.
func TestRatingAuthorFilter(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Author")
	ctx := context.Background()

	classID := f.owner + 100
	exec(t, `UPDATE directory.wbt_auth SET can_login = true WHERE id = $1`, f.owner)
	exec(t, `INSERT INTO directory.wbt_class (id, dc, name) VALUES ($1, $2, 'rating')`, classID, f.dc)
	exec(t, `INSERT INTO directory.wbt_default_acl (object, grantor, subject, access) VALUES ($1, $2, $3, $4)`,
		classID, f.owner, f.role, store.AccessRead)

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3))
	require.NoError(t, err)

	got, err := testRatingStore().Read(ctx, f.dc, rated.ID, &store.AuthorFilter{Roles: []int64{f.role}})
	require.NoError(t, err)
	assert.Equal(t, rated.ID, got.ID)

	_, err = testRatingStore().Read(ctx, f.dc, rated.ID, &store.AuthorFilter{Roles: []int64{f.role + 1}})
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	items, _, err := testRatingStore().Search(ctx, f.dc, &model.RatingSearch{}, &store.AuthorFilter{Roles: []int64{f.role + 1}})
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
	ctx := context.Background()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3))
	require.NoError(t, err)

	own := &store.AuthorFilter{UserID: f.owner, Roles: []int64{f.owner}}
	stranger := &store.AuthorFilter{UserID: f.other, Roles: []int64{f.other}}

	got, err := testRatingStore().Read(ctx, f.dc, rated.ID, own)
	require.NoError(t, err)
	assert.Equal(t, rated.ID, got.ID)

	items, _, err := testRatingStore().Search(ctx, f.dc, &model.RatingSearch{}, own)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, rated.ID, items[0].ID)

	_, err = testRatingStore().Read(ctx, f.dc, rated.ID, stranger)
	requireCode(t, err, "audit.rating.not_found", codes.NotFound)

	items, _, err = testRatingStore().Search(ctx, f.dc, &model.RatingSearch{}, stranger)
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
	ctx := context.Background()

	a, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 1))
	require.NoError(t, err)

	in := rateInput(f, sc, 5)
	in.Comment = "Great call"
	b, err := testRatingStore().Create(ctx, f.dc, in)
	require.NoError(t, err)

	search := func(p model.RatingSearch) []int64 {
		items, _, err := testRatingStore().Search(ctx, f.dc, &p, nil)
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
	assert.Equal(t, []int64{a.ID}, search(model.RatingSearch{InteractionIDs: []uuid.UUID{a.InteractionID}}))
	assert.Equal(t, []int64{a.ID, b.ID}, search(model.RatingSearch{Types: []model.InteractionType{model.InteractionTypeCall}}))
	assert.Empty(t, search(model.RatingSearch{Types: []model.InteractionType{model.InteractionTypeChat}}))
	assert.Equal(t, []int64{a.ID, b.ID}, search(model.RatingSearch{ScorecardIDs: []int64{int64(sc.ID)}, RatedUserIDs: []int64{f.other}}))
	assert.Empty(t, search(model.RatingSearch{CreatedAtFrom: time.Now().Add(time.Hour)}))

	// Default fields leave answers and criteria out.
	items, _, err := testRatingStore().Search(ctx, f.dc, &model.RatingSearch{IDs: []int64{a.ID}}, nil)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Empty(t, items[0].Answers)
	assert.Nil(t, items[0].Snapshot)
}

// A leg is rated on the operator the evaluable legs of its root give it; the domain limits the lookup.
func TestRatingCallOwner(t *testing.T) {
	f, other := newFixture(t), newFixture(t)
	ctx := context.Background()
	root, transferred, noAgent := uuid.New(), uuid.New(), uuid.New()
	started := time.Now().Add(-time.Hour).Truncate(time.Second)

	exec(t, `INSERT INTO call_center.cc_calls_history (id, domain_id, user_id, parent_id, created_at) VALUES
		($1, $4, $5, NULL, $6), ($2, $4, $7, $1, $6::timestamptz + interval '1 minute'), ($3, $4, NULL, $1, $6)`,
		root, transferred, noAgent, f.dc, f.other, started, f.owner)

	got, err := testRatingStore().CallOwner(ctx, f.dc, root)
	require.NoError(t, err)
	assert.Equal(t, f.other, got.UserID)
	assert.Equal(t, root, got.ParentID)
	assert.True(t, started.Equal(got.CreatedAt))

	got, err = testRatingStore().CallOwner(ctx, f.dc, transferred)
	require.NoError(t, err)
	assert.Equal(t, f.owner, got.UserID)
	assert.Equal(t, root, got.ParentID, "a transferred leg belongs to its root call")

	_, err = testRatingStore().CallOwner(ctx, f.dc, noAgent)
	requireCode(t, err, "audit.rating.call_not_evaluable", codes.FailedPrecondition)

	_, err = testRatingStore().CallOwner(ctx, other.dc, root)
	requireCode(t, err, "audit.rating.call_not_found", codes.NotFound)
}

// A chat period is rated once closed and when it belongs to an operator: a Webitel user, not a bot.
func TestRatingChatOwner(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	thread := uuid.New()

	period := func(issuer, subject string, bot, closed bool) uuid.UUID {
		var contact, id uuid.UUID

		db, err := testPM.Primary()
		require.NoError(t, err)
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO im_contact.contact (domain_id, issuer_id, subject_id)
			VALUES ($1, $2, $3) RETURNING id`, f.dc, issuer, subject).Scan(&contact))

		deletedAt := any(nil)
		if closed {
			deletedAt = time.Now()
		}

		require.NoError(t, db.QueryRow(ctx, `INSERT INTO im_thread.thread_dialog (domain_id, thread_id, member_id, is_bot, deleted_at)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, f.dc, thread, contact, bot, deletedAt).Scan(&id))

		return id
	}
	operator := strconv.FormatInt(f.other, 10)

	tests := []struct {
		name string
		id   uuid.UUID
		want string
		user int64
	}{
		{"missing", uuid.New(), "audit.rating.chat_not_found", 0},
		{"active", period("webitel", operator, false, false), "audit.rating.chat_active", 0},
		{"bot", period("webitel", operator, true, true), "audit.rating.chat_bot", 0},
		{"customer", period("telegram", "12345", false, true), "audit.rating.chat_not_operator", 0},
		{"bad subject", period("webitel", "admin", false, true), "audit.rating.chat_operator_unknown", 0},
		{"closed", period("webitel", operator, false, true), "", f.other},
		// After a transfer the next operator has a period of their own in the same thread.
		{"transferred to", period("webitel", strconv.FormatInt(f.owner, 10), false, true), "", f.owner},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := testRatingStore().ChatOwner(ctx, f.dc, tt.id)
			if tt.want == "" {
				require.NoError(t, err)
				assert.Equal(t, tt.user, got.UserID)
				assert.Equal(t, uuid.Nil, got.ParentID)
				assert.False(t, got.CreatedAt.IsZero())

				return
			}

			require.Error(t, err)

			id, _ := errors.Lookup(err, errors.ErrKeyID)
			assert.Equal(t, tt.want, id, fmt.Sprint(err))

			if tt.name != "missing" {
				assert.Equal(t, codes.FailedPrecondition, errors.Code(err), "the chat period refuses the rating")
			}
		})
	}

	_, err := testRatingStore().ChatOwner(ctx, f.dc+1000, tests[len(tests)-1].id)
	requireCode(t, err, "audit.rating.chat_not_found", codes.NotFound)
}

// The DB keeps "N/A or a score" even if the code does not.
func TestRatingConstraints(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Checks")
	rated, err := testRatingStore().Create(context.Background(), f.dc, rateInput(f, sc, 1))
	require.NoError(t, err)

	db, err := testPM.Primary()
	require.NoError(t, err)

	_, err = db.Exec(context.Background(),
		`INSERT INTO audit.rating_answer (rating_id, criterion_id, score, na) VALUES ($1, gen_random_uuid(), 1, true)`, rated.ID)
	require.ErrorContains(t, err, "rating_answer_state_check")
}

// A call rating needs its root call; a chat rating has none.
func TestRatingInteractionParent(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Parent")
	ctx := context.Background()

	exec(t, `UPDATE audit.scorecard SET types = '{1,2}' WHERE id = $1`, sc.ID)

	in := rateInput(f, sc, 3)
	in.InteractionParentID = uuid.Nil
	_, err := testRatingStore().Create(ctx, f.dc, in)
	requireCode(t, err, "store.pg.check", codes.InvalidArgument)
	got, _ := errors.Lookup(err, "constraint")
	assert.Equal(t, "rating_call_parent_check", got)

	in.InteractionType = model.InteractionTypeChat
	chat, err := testRatingStore().Create(ctx, f.dc, in)
	require.NoError(t, err)

	db, err := testPM.Primary()
	require.NoError(t, err)

	var isNull bool
	require.NoError(t, db.QueryRow(ctx, `SELECT interaction_parent_id IS NULL FROM audit.rating WHERE id = $1`, chat.ID).Scan(&isNull))
	assert.True(t, isNull)
}

// The store, not the caller, owns the score: Update recomputes it on the rating's snapshot after mutate.
func TestRatingUpdateRecomputesScore(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Recompute")
	ctx := context.Background()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 4))
	require.NoError(t, err)

	// mutate changes the answer and leaves the old score in place.
	got, err := testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(5)}}

		return nil
	})
	require.NoError(t, err)
	assert.InDelta(t, 100, got.ScoreRequired, 1e-9)

	// An answer the snapshot does not accept fails and keeps the stored rating.
	_, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Answers = []model.Answer{{CriterionID: crit(sc, 0).ID, Score: f32(99)}}

		return nil
	})
	requireCode(t, err, "audit.rating.answer_invalid", codes.InvalidArgument)

	again, err := testRatingStore().Read(ctx, f.dc, rated.ID, nil)
	require.NoError(t, err)
	assert.InDelta(t, 100, again.ScoreRequired, 1e-9)

	// A comment-only change neither checks nor rescores the answers: a copied score stays as stored.
	exec(t, `UPDATE audit.rating SET score_required = 42 WHERE id = $1`, rated.ID)

	got, err = testRatingStore().Update(ctx, f.dc, rated.ID, nil, func(r *model.Rating) error {
		r.Comment = "only the comment"

		return nil
	})
	require.NoError(t, err)
	assert.InDelta(t, 42, got.ScoreRequired, 1e-9)
	assert.Equal(t, "only the comment", got.Comment)
}

// Update rewrites only the answers that changed and deletes the rows of answers that were dropped.
func TestRatingUpdateWritesChangedAnswersOnly(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Answers")
	ctx := context.Background()

	in := rateInput(f, sc, 4)
	in.Answers = append(in.Answers, model.Answer{CriterionID: crit(sc, 1).ID, Score: f32(2)})

	rated, err := testRatingStore().Create(ctx, f.dc, in)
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
			{CriterionID: crit(sc, 1).ID, Score: f32(-1), Comment: "rude"},
		}

		return nil
	})
	require.NoError(t, err)
	require.Len(t, got.Answers, 2)
	assert.Equal(t, scoreRow, xmin(crit(sc, 0).ID), "the unchanged answer row is not rewritten")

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
	ctx := context.Background()

	rated, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3))
	require.NoError(t, err)

	gone := f.other + 1_000_000
	exec(t, `UPDATE audit.rating SET created_by = NULL, rated_user_id = $2 WHERE id = $1`, rated.ID, gone)

	got, err := testRatingStore().Read(ctx, f.dc, rated.ID, nil)
	require.NoError(t, err)
	assert.Zero(t, got.CreatedBy)
	assert.Equal(t, &model.Lookup{ID: gone}, got.RatedUser, "a deleted rated user keeps the id")
}

// A scorecard with ratings cannot be deleted even when editable was left true: the FK refuses.
func TestRatingBlocksScorecardDelete(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Has ratings")
	ctx := context.Background()

	_, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3))
	require.NoError(t, err)

	exec(t, `UPDATE audit.scorecard SET editable = true WHERE id = $1`, sc.ID)

	err = newStore().Delete(ctx, f.dc, sc.ID, nil)
	requireCode(t, err, "store.pg.foreign_key", codes.FailedPrecondition)
}

// Update and Delete go through the author filter with their own bits; chats are filtered like calls.
func TestRatingUpdateAndChatAuthorFilter(t *testing.T) {
	f := newFixture(t)
	sc := create(t, f, "Author update")
	ctx := context.Background()

	exec(t, `UPDATE audit.scorecard SET types = '{1,2}' WHERE id = $1`, sc.ID)

	classID := f.owner + 100
	exec(t, `UPDATE directory.wbt_auth SET can_login = true WHERE id = $1`, f.owner)
	exec(t, `INSERT INTO directory.wbt_class (id, dc, name) VALUES ($1, $2, 'rating')`, classID, f.dc)
	exec(t, `INSERT INTO directory.wbt_default_acl (object, grantor, subject, access) VALUES ($1, $2, $3, $4)`,
		classID, f.owner, f.role, store.AccessRead|store.AccessUpdate)

	call, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 3))
	require.NoError(t, err)

	chatIn := rateInput(f, sc, 3)
	chatIn.InteractionType = model.InteractionTypeChat
	chat, err := testRatingStore().Create(ctx, f.dc, chatIn)
	require.NoError(t, err)

	same := func(r *model.Rating) error {
		r.Comment = "edited"

		return nil
	}
	allowed, denied := &store.AuthorFilter{Roles: []int64{f.role}}, &store.AuthorFilter{Roles: []int64{f.role + 1}}

	for _, id := range []int64{call.ID, chat.ID} {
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
	ctx := context.Background()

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
		out, err := testRatingStore().Create(ctx, f.dc, rateInput(f, sc, 8))
		done <- result{out, err}
	}()

	require.True(t, waitForLockWaiters(t, 1, "audit.scorecard"))
	require.NoError(t, saver.Commit(ctx))

	res := <-done
	require.NoError(t, res.err)
	assert.Equal(t, int16(10), crit(res.out.Snapshot, 0).Max, "the snapshot is the saved form")
	assert.InDelta(t, 80, res.out.ScoreRequired, 1e-9) // 8 of 10
}
