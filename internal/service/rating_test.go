package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

func testRatingService(t *testing.T) (*RatingService, *mocks.MockRatingStore) {
	t.Helper()

	m := mocks.NewMockRatingStore(gomock.NewController(t))

	return NewRatingService(m), m
}

func ratingCtx(t *testing.T, method string, super bool) context.Context {
	t.Helper()

	return classCtx(t, "rating", method, super)
}

func f32(v float32) *float32 { return &v }

func TestRatingNoSession(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	svc, _ := testRatingService(t)
	ctx := context.Background()

	_, err := svc.Create(ctx, &model.Rating{InteractionType: model.InteractionTypeCall, InteractionID: uuid.New()})
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, err = svc.Read(ctx, 1)
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, _, err = svc.Search(ctx, &model.RatingSearch{})
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, err = svc.Update(ctx, 1, &model.Rating{}, model.MaskRatingAll)
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, err = svc.Delete(ctx, 1)
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))
}

// The rated operator, the root call and the leg start come from the call, the author from the session.
func TestRatingCreateCall(t *testing.T) {
	svc, m := testRatingService(t)
	call, root, started := uuid.New(), uuid.New(), time.UnixMilli(1_700_000_000_000)
	ctx := ratingCtx(t, auditv1.RatingService_CreateRating_FullMethodName, false)

	m.EXPECT().CallOwner(gomock.Any(), testDomain, call).
		Return(model.InteractionOwner{UserID: 77, ParentID: root, CreatedAt: started}, nil)
	m.EXPECT().Create(gomock.Any(), testDomain, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int64, in *model.Rating) (*model.RatingView, error) {
			assert.Equal(t, int64(77), in.RatedUserID)
			assert.Equal(t, root, in.InteractionParentID)
			assert.Equal(t, started, in.InteractionCreatedAt)
			assert.Equal(t, testUser, in.CreatedBy)
			assert.Equal(t, testUser, in.UpdatedBy)

			return &model.RatingView{Rating: *in}, nil
		})

	_, err := svc.Create(ctx, &model.Rating{
		ScorecardID: 3, InteractionType: model.InteractionTypeCall, InteractionID: call, RatedUserID: 5,
	})
	require.NoError(t, err)
}

func TestRatingCreateChat(t *testing.T) {
	svc, m := testRatingService(t)
	period, started := uuid.New(), time.UnixMilli(1_700_000_000_000)
	ctx := ratingCtx(t, auditv1.RatingService_CreateRating_FullMethodName, true)

	m.EXPECT().ChatOwner(gomock.Any(), testDomain, period).
		Return(model.InteractionOwner{UserID: 8, CreatedAt: started}, nil)
	m.EXPECT().Create(gomock.Any(), testDomain, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int64, in *model.Rating) (*model.RatingView, error) {
			assert.Equal(t, int64(8), in.RatedUserID)
			assert.Equal(t, uuid.Nil, in.InteractionParentID)
			assert.Equal(t, started, in.InteractionCreatedAt)

			return &model.RatingView{Rating: *in}, nil
		})

	_, err := svc.Create(ctx, &model.Rating{ScorecardID: 3, InteractionType: model.InteractionTypeChat, InteractionID: period})
	require.NoError(t, err)
}

// Only calls and chats are rated; an interaction the store rejects stops the create.
func TestRatingCreateInteraction(t *testing.T) {
	svc, m := testRatingService(t)
	ctx := ratingCtx(t, auditv1.RatingService_CreateRating_FullMethodName, false)

	for _, typ := range []model.InteractionType{0, model.InteractionTypeEmail} {
		_, err := svc.Create(ctx, &model.Rating{ScorecardID: 1, InteractionType: typ, InteractionID: uuid.New()})
		assert.Equal(t, "audit.rating.interaction_type", errors.ID(err))
		assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	}

	m.EXPECT().ChatOwner(gomock.Any(), testDomain, gomock.Any()).Return(model.InteractionOwner{}, errors.NotFound("chat"))

	_, err := svc.Create(ctx, &model.Rating{ScorecardID: 1, InteractionType: model.InteractionTypeChat, InteractionID: uuid.New()})
	assert.Equal(t, codes.NotFound, errors.Code(err))
}

func TestRatingCreateOwnInteraction(t *testing.T) {
	svc, m := testRatingService(t)
	ctx := ratingCtx(t, auditv1.RatingService_CreateRating_FullMethodName, true)

	m.EXPECT().CallOwner(gomock.Any(), testDomain, gomock.Any()).Return(model.InteractionOwner{UserID: testUser}, nil)

	_, err := svc.Create(ctx, &model.Rating{ScorecardID: 1, InteractionType: model.InteractionTypeCall, InteractionID: uuid.New()})
	assert.Equal(t, "audit.rating.own_interaction", errors.ID(err))
	assert.Equal(t, codes.FailedPrecondition, errors.Code(err))
}

// Read, Search and Delete are limited by the author filter unless the session holds the class-wide permission.
func TestRatingAuthorFilter(t *testing.T) {
	for name, tt := range map[string]struct {
		super bool
		want  *store.AuthorFilter
	}{
		"record level": {false, &store.AuthorFilter{UserID: testUser, Roles: []int64{testUser, testRole}}},
		"class wide":   {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			svc, m := testRatingService(t)

			m.EXPECT().Read(gomock.Any(), testDomain, int64(5), tt.want).Return(&model.RatingView{}, nil)
			_, err := svc.Read(ratingCtx(t, auditv1.RatingService_ReadRating_FullMethodName, tt.super), 5)
			require.NoError(t, err)

			m.EXPECT().Search(gomock.Any(), testDomain, gomock.Any(), tt.want).Return(nil, false, nil)
			_, _, err = svc.Search(ratingCtx(t, auditv1.RatingService_SearchRatings_FullMethodName, tt.super), &model.RatingSearch{})
			require.NoError(t, err)

			m.EXPECT().Delete(gomock.Any(), testDomain, int64(5), tt.want).Return(&model.RatingView{}, nil)
			_, err = svc.Delete(ratingCtx(t, auditv1.RatingService_DeleteRating_FullMethodName, tt.super), 5)
			require.NoError(t, err)
		})
	}
}

// updated_by/at of an answer change only when its score, N/A or comment changed.
func TestRatingUpdateStampsChangedAnswersOnly(t *testing.T) {
	svc, m := testRatingService(t)
	now := time.UnixMilli(1_800_000_000_000)
	svc.now = func() time.Time { return now }

	kept, changed, added, old := uuid.New(), uuid.New(), uuid.New(), time.UnixMilli(1_700_000_000_000)
	stored := &model.Rating{
		Comment: "old",
		Answers: []model.Answer{
			{CriterionID: kept, Score: f32(2), Comment: "c", UpdatedAt: old, UpdatedBy: 9},
			{CriterionID: changed, Score: f32(1), UpdatedAt: old, UpdatedBy: 9},
		},
	}

	m.EXPECT().Update(gomock.Any(), testDomain, int64(5), &store.AuthorFilter{UserID: testUser, Roles: []int64{testUser, testRole}}, gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ int64, _ *store.AuthorFilter, mutate func(*model.Rating) error) (*model.RatingView, error) {
			require.NoError(t, mutate(stored))

			return &model.RatingView{Rating: *stored}, nil
		})

	_, err := svc.Update(ratingCtx(t, auditv1.RatingService_UpdateRating_FullMethodName, false), 5, &model.Rating{
		Comment: "new",
		Answers: []model.Answer{
			{CriterionID: kept, Score: f32(2), Comment: "c"},
			{CriterionID: changed, Score: f32(3)},
			{CriterionID: added, NA: true},
		},
	}, model.MaskRatingAll)
	require.NoError(t, err)

	assert.Equal(t, "new", stored.Comment)
	assert.Equal(t, testUser, stored.UpdatedBy)
	require.Len(t, stored.Answers, 3)
	assert.Equal(t, model.Answer{CriterionID: kept, Score: f32(2), Comment: "c", UpdatedAt: old, UpdatedBy: 9}, stored.Answers[0])
	assert.Equal(t, now, stored.Answers[1].UpdatedAt)
	assert.Equal(t, testUser, stored.Answers[1].UpdatedBy)
	assert.Equal(t, testUser, stored.Answers[2].UpdatedBy)
}
