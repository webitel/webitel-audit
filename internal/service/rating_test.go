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

	authpb "buf.build/gen/go/webitel/webitel-go/protocolbuffers/go"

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
	ctx := t.Context()

	_, err := svc.Create(ctx, &model.Rating{InteractionID: "call-1"})
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, err = svc.Get(ctx, 1, nil)
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, _, err = svc.List(ctx, &model.RatingSearch{})
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, err = svc.Update(ctx, 1, &model.Rating{}, model.RatingMaskAll)
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))

	_, err = svc.Delete(ctx, 1)
	assert.Equal(t, codes.Unauthenticated, errors.Code(err))
}

// Create reads the scorecard the way ScorecardService.Read does: the class right first, then its ACL unless the
// session holds the class-wide permission.
func TestRatingCreateScorecardAccess(t *testing.T) {
	rating := &authpb.Objclass{Class: "rating", Rbac: true}
	roles := &store.RBAC{Roles: []int64{testUser, testRole}}

	tests := []struct {
		name      string
		super     bool
		scorecard *authpb.Objclass
		wantRBAC  *store.RBAC
		wantErr   string
	}{
		{name: "scorecard acl", scorecard: &authpb.Objclass{Class: "cc_audit_form", Rbac: true}, wantRBAC: roles},
		{name: "class wide", super: true, scorecard: &authpb.Objclass{Class: "cc_audit_form", Rbac: true}},
		{name: "no acl on scorecards", scorecard: &authpb.Objclass{Class: "cc_audit_form"}},
		{name: "no scorecard class", wantErr: "auth.permission"},
		{name: "no read right", scorecard: &authpb.Objclass{Class: "cc_audit_form", Obac: true, Access: "w"}, wantErr: "auth.permission"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, m := testRatingService(t)

			scopes := []*authpb.Objclass{rating}
			if tt.scorecard != nil {
				scopes = append(scopes, tt.scorecard)
			}

			ctx := scopesCtx(t, auditv1.RatingService_CreateRating_FullMethodName, tt.super, scopes...)

			if tt.wantErr == "" {
				m.EXPECT().Create(gomock.Any(), testDomain, gomock.Any(), tt.wantRBAC).
					DoAndReturn(func(_ context.Context, _ int64, in *model.Rating, _ *store.RBAC) (*model.RatingView, error) {
						assert.Equal(t, "call-1", in.InteractionID)
						assert.Zero(t, in.RatedUserID)
						assert.Equal(t, testUser, in.CreatedBy)
						assert.Equal(t, testUser, in.UpdatedBy)

						return &model.RatingView{Rating: *in}, nil
					})
			}

			_, err := svc.Create(ctx, &model.Rating{ScorecardID: 3, InteractionID: "call-1"})
			if tt.wantErr != "" {
				assert.Equal(t, tt.wantErr, errors.ID(err))
				assert.Equal(t, codes.PermissionDenied, errors.Code(err))

				return
			}

			require.NoError(t, err)
		})
	}
}

// Get, List and Delete are limited by the author filter unless the session holds the class-wide permission.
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

			m.EXPECT().Get(gomock.Any(), testDomain, int64(5), []string{"id"}, tt.want).Return(&model.RatingView{}, nil)
			_, err := svc.Get(ratingCtx(t, auditv1.RatingService_GetRating_FullMethodName, tt.super), 5, []string{"id"})
			require.NoError(t, err)

			m.EXPECT().List(gomock.Any(), testDomain, gomock.Any(), tt.want).Return(nil, false, nil)
			_, _, err = svc.List(ratingCtx(t, auditv1.RatingService_ListRatings_FullMethodName, tt.super), &model.RatingSearch{})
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
	}, model.RatingMaskAll)
	require.NoError(t, err)

	assert.Equal(t, "new", stored.Comment)
	assert.Equal(t, testUser, stored.UpdatedBy)
	require.Len(t, stored.Answers, 3)
	assert.Equal(t, model.Answer{CriterionID: kept, Score: f32(2), Comment: "c", UpdatedAt: old, UpdatedBy: 9}, stored.Answers[0])
	assert.Equal(t, now, stored.Answers[1].UpdatedAt)
	assert.Equal(t, testUser, stored.Answers[1].UpdatedBy)
	assert.Equal(t, testUser, stored.Answers[2].UpdatedBy)
}
