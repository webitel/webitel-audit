package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	authpb "buf.build/gen/go/webitel/webitel-go/protocolbuffers/go"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

const (
	testDomain = int64(1)
	testUser   = int64(2)
	testRole   = int64(10)
)

// fakeUserInfo is go.webitel.app returning one fixed session.
type fakeUserInfo struct{ info *authpb.Userinfo }

func (f fakeUserInfo) UserInfo(context.Context, *authpb.UserinfoRequest, ...grpc.CallOption) (*authpb.Userinfo, error) {
	return f.info, nil
}

// fakeMethodStream gives the context the method name grpc.Method reads inside a server.
type fakeMethodStream struct{ method string }

func (f fakeMethodStream) Method() string             { return f.method }
func (fakeMethodStream) SetHeader(metadata.MD) error  { return nil }
func (fakeMethodStream) SendHeader(metadata.MD) error { return nil }
func (fakeMethodStream) SetTrailer(metadata.MD) error { return nil }

// callCtx returns the context the auth interceptor hands to a handler of method; with super the
// session holds the class-wide permissions, so no record-level check is required.
func callCtx(t *testing.T, method string, super bool) context.Context {
	t.Helper()

	return classCtx(t, "cc_audit_form", method, super)
}

func classCtx(t *testing.T, class, method string, super bool) context.Context {
	t.Helper()

	return scopesCtx(t, method, super, &authpb.Objclass{Class: class, Rbac: true})
}

func scopesCtx(t *testing.T, method string, super bool, scopes ...*authpb.Objclass) context.Context {
	t.Helper()

	info := &authpb.Userinfo{
		Dc: testDomain, UserId: testUser,
		Roles:   []*authpb.ObjectId{{Id: testRole}},
		License: []*authpb.LicenseUser{{Prod: "QUALITY_AUDITOR"}},
		Scope:   scopes,
	}
	if super {
		info.Permissions = []*authpb.Permission{{Id: "add"}, {Id: "read"}, {Id: "write"}, {Id: "delete"}}
	}

	client := auth.New(fakeUserInfo{info}, auth.WithCacheTTL(0))

	t.Cleanup(func() { _ = client.Close() })

	authorizer, err := auth.NewAuthorizer(client, auditv1.WebitelAPI)
	require.NoError(t, err)

	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(auth.TokenHeader, "token"))
	ctx, err = authorizer.Authorize(grpc.NewContextWithServerTransportStream(ctx, fakeMethodStream{method}))
	require.NoError(t, err)

	return ctx
}

func newService(t *testing.T) (*ScorecardService, *mocks.MockScorecardStore) {
	t.Helper()

	m := mocks.NewMockScorecardStore(gomock.NewController(t))

	return NewScorecardService(m), m
}

func validScorecard() *model.Scorecard {
	return &model.Scorecard{
		DomainID: 99, // must be ignored: the domain comes from the session
		Name:     "Quality",
		Enabled:  true,
		Types:    []model.InteractionType{model.InteractionTypeCall},
		Items: []model.Item{{Criterion: &model.Criterion{
			Type: model.CriterionTypeScore, Text: "Greeting", Required: true, Min: 0, Max: 5, Weight: 1,
		}}},
	}
}

func TestCreate(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_CreateScorecard_FullMethodName, false)

	m.EXPECT().Create(ctx, testDomain, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ int64, in *model.Scorecard) (*model.ScorecardView, error) {
			assert.Equal(t, testUser, in.CreatedBy)
			assert.Equal(t, testUser, in.UpdatedBy)
			assert.NotEqual(t, uuid.Nil, in.Criteria()[0].ID, "normalized before the store")

			return &model.ScorecardView{Scorecard: *in}, nil
		},
	)

	_, err := svc.Create(ctx, validScorecard())
	require.NoError(t, err)
}

func TestInvalidScorecardNeverReachesStore(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	svc, _ := newService(t)

	bad := validScorecard()
	bad.Name = "ab"

	_, err := svc.Create(callCtx(t, auditv1.ScorecardService_CreateScorecard_FullMethodName, false), bad)
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
}

func TestNoSessionNeverReachesStore(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no session": t.Context(),
		// A session without a user cannot fill created_by/updated_by (NOT NULL).
		"session without user": auth.ContextWithSession(t.Context(), &auth.Session{DomainID: testDomain}),
	} {
		t.Run(name, func(t *testing.T) {
			// The mock has no expectations: any store call fails the test.
			svc, _ := newService(t)

			_, err := svc.Create(ctx, validScorecard())
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "create")

			_, err = svc.Read(ctx, 1)
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "read")

			_, _, err = svc.Search(ctx, &model.ScorecardSearch{})
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "search")

			_, err = svc.Update(ctx, &model.Scorecard{ID: 1, Name: "Renamed"}, []string{model.ScorecardMaskName})
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "update")

			err = svc.Delete(ctx, 1)
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "delete")
		})
	}
}

func TestRBACOnlyWhenRequired(t *testing.T) {
	limited := &store.RBAC{Roles: []int64{testUser, testRole}}

	for _, tt := range []struct {
		name  string
		super bool
		want  *store.RBAC
	}{
		{"record-level check", false, limited},
		{"class-wide permission", true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, m := newService(t)
			params := &model.ScorecardSearch{Q: "x"}

			m.EXPECT().Read(gomock.Any(), testDomain, int32(3), tt.want).Return(&model.ScorecardView{}, nil)
			m.EXPECT().Search(gomock.Any(), testDomain, params, tt.want).Return(nil, false, nil)
			m.EXPECT().Delete(gomock.Any(), testDomain, int32(3), tt.want).Return(nil)
			m.EXPECT().Patch(gomock.Any(), testDomain, int32(3), tt.want, gomock.Any()).Return(&model.ScorecardView{}, nil)

			_, err := svc.Read(callCtx(t, auditv1.ScorecardService_ReadScorecard_FullMethodName, tt.super), 3)
			require.NoError(t, err)

			_, _, err = svc.Search(callCtx(t, auditv1.ScorecardService_SearchScorecards_FullMethodName, tt.super), params)
			require.NoError(t, err)

			err = svc.Delete(callCtx(t, auditv1.ScorecardService_DeleteScorecard_FullMethodName, tt.super), 3)
			require.NoError(t, err)

			_, err = svc.Update(callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, tt.super),
				&model.Scorecard{ID: 3}, []string{model.ScorecardMaskName})
			require.NoError(t, err)
		})
	}
}

// current is a stored editable form: a group with one criterion in it.
func current() *model.ScorecardView {
	sc := validScorecard()
	sc.ID = 3
	sc.DomainID = testDomain
	sc.Description = "old description"
	sc.TeamIDs = []int64{7}
	sc.CreatedBy = 5
	sc.Editable = true

	c := *sc.Items[0].Criterion
	c.ID = uuid.New()
	c.Weight = 2
	sc.Items = []model.Item{{Group: &model.Group{ID: uuid.New(), Name: "Opening", Criteria: []model.Criterion{c}}}}

	return &model.ScorecardView{Scorecard: *sc}
}

// patchOn makes the store mock run the service callback on was, as the store does under its row lock.
func patchOn(m *mocks.MockScorecardStore, ctx context.Context, was *model.ScorecardView, check func(*model.Scorecard)) {
	m.EXPECT().Patch(ctx, testDomain, was.ID, gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ int64, _ int32, _ *store.RBAC, mutate func(*model.Scorecard, bool) error) (*model.ScorecardView, error) {
			next := was.Clone()
			if err := mutate(&next, was.Editable); err != nil {
				return nil, err
			}

			if check != nil {
				check(&next)
			}

			return &model.ScorecardView{Scorecard: next}, nil
		},
	)
}

func TestUpdateAppliesOnlyMaskedFields(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, false)
	was := current()

	// The request carries other values everywhere; only name is in the mask.
	in := &model.Scorecard{ID: 3, Name: "  New name ", Description: "ignored", TeamIDs: []int64{8}}

	patchOn(m, ctx, was, func(got *model.Scorecard) {
		assert.Equal(t, "New name", got.Name, "masked and normalized")
		assert.Equal(t, "old description", got.Description)
		assert.Equal(t, []int64{7}, got.TeamIDs)
		assert.Equal(t, was.Items, got.Items, "items kept when not in the mask")
		assert.Equal(t, int64(5), got.CreatedBy)
		assert.Equal(t, testUser, got.UpdatedBy)
	})

	_, err := svc.Update(ctx, in, []string{model.ScorecardMaskName})
	require.NoError(t, err)
}

func TestUpdateAllFields(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, false)

	in := validScorecard()
	in.ID, in.Name, in.Description, in.Enabled = 3, "All", "d", false
	in.Types = []model.InteractionType{model.InteractionTypeEmail}

	patchOn(m, ctx, current(), func(got *model.Scorecard) {
		assert.Equal(t, "All", got.Name)
		assert.Equal(t, "d", got.Description)
		assert.False(t, got.Enabled)
		assert.Equal(t, []model.InteractionType{model.InteractionTypeEmail}, got.Types)
		assert.Nil(t, got.TeamIDs, "an omitted value in the mask clears the field")
		require.Len(t, got.Items, 1)
		assert.NotNil(t, got.Items[0].Criterion)
	})

	_, err := svc.Update(ctx, in, model.ScorecardMaskAll)
	require.NoError(t, err)
}

func TestUpdateReplacesItemsInMask(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, false)

	in := &model.Scorecard{ID: 3, Items: []model.Item{
		{Criterion: &model.Criterion{Type: model.CriterionTypeYes, Text: "Polite"}},
		{Criterion: &model.Criterion{Type: model.CriterionTypeScore, Text: "Solved", Required: true, Max: 3, Weight: 1}},
	}}

	patchOn(m, ctx, current(), func(got *model.Scorecard) {
		require.Len(t, got.Items, 2, "the whole structure is replaced, the group is gone")
		assert.Equal(t, "Polite", got.Items[0].Criterion.Text)
		assert.Equal(t, "Quality", got.Name)
	})

	_, err := svc.Update(ctx, in, []string{model.ScorecardMaskItems})
	require.NoError(t, err)
}

// A group left out of items is deleted; a criterion the client moved out of it stays with its id.
func TestUpdateDroppedGroupKeepsMovedCriteria(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, false)
	was := current()

	moved := was.Items[0].Group.Criteria[0]
	in := &model.Scorecard{ID: 3, Items: []model.Item{{Criterion: &moved}}}

	patchOn(m, ctx, was, func(got *model.Scorecard) {
		require.Len(t, got.Items, 1)
		require.NotNil(t, got.Items[0].Criterion)
		assert.Equal(t, moved.ID, got.Items[0].Criterion.ID, "the criterion keeps its id")
	})

	_, err := svc.Update(ctx, in, []string{model.ScorecardMaskItems})
	require.NoError(t, err)
}

func TestUpdateInvalidAfterMerge(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, false)

	// A nil check: if the merged form passed, the store would return no error and the assert below fails.
	patchOn(m, ctx, current(), nil)

	// A form needs at least one interaction type.
	_, err := svc.Update(ctx, &model.Scorecard{ID: 3}, []string{model.ScorecardMaskTypes})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
}

// On a form with evaluations (editable = false) only descriptive fields change; a structural change is rejected before the store writes anything.
func TestUpdateFrozenStructure(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mask   []string
		in     func(was *model.ScorecardView) *model.Scorecard
		wantID string // empty: allowed
	}{
		{
			"descriptive change allowed",
			[]string{model.ScorecardMaskName, model.ScorecardMaskDescription, model.ScorecardMaskTeams, model.ScorecardMaskItems},
			func(was *model.ScorecardView) *model.Scorecard {
				in := was.Clone()
				in.Name, in.Description, in.TeamIDs = "Renamed", "new", []int64{8}
				in.Items[0].Group.Name = "Start"
				in.Items[0].Group.Criteria[0].Description = "hint"

				return &in
			}, "",
		},
		{
			"criterion weight is frozen",
			[]string{model.ScorecardMaskItems},
			func(was *model.ScorecardView) *model.Scorecard {
				in := was.Clone()
				in.Items[0].Group.Criteria[0].Weight = 3

				return &in
			}, "audit.scorecard.not_editable",
		},
		{
			"moving a criterion out of its group is frozen",
			[]string{model.ScorecardMaskItems},
			func(was *model.ScorecardView) *model.Scorecard {
				in := was.Clone()
				c := in.Items[0].Group.Criteria[0]
				in.Items[0].Group.Criteria = nil
				in.Items = append(in.Items, model.Item{Criterion: &c})

				return &in
			}, "audit.scorecard.not_editable",
		},
		{
			"interaction type is frozen",
			[]string{model.ScorecardMaskTypes},
			func(*model.ScorecardView) *model.Scorecard {
				return &model.Scorecard{ID: 3, Types: []model.InteractionType{model.InteractionTypeChat}}
			}, "audit.scorecard.not_editable",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, m := newService(t)
			ctx := callCtx(t, auditv1.ScorecardService_UpdateScorecard_FullMethodName, false)
			was := current()
			was.Editable = false

			patchOn(m, ctx, was, nil)

			_, err := svc.Update(ctx, tt.in(was), tt.mask)
			if tt.wantID == "" {
				require.NoError(t, err)

				return
			}

			assert.Equal(t, codes.FailedPrecondition, errors.Code(err))
			assert.Equal(t, tt.wantID, errors.ID(err))
		})
	}
}

// The agent comes from the request (the agent being rated), not from the session.
func TestSearchAgentFromRequest(t *testing.T) {
	svc, m := newService(t)
	ctx := callCtx(t, auditv1.ScorecardService_SearchScorecards_FullMethodName, true)

	m.EXPECT().Search(ctx, testDomain, &model.ScorecardSearch{UserID: 999}, nil).Return(nil, false, nil)

	_, _, err := svc.Search(ctx, &model.ScorecardSearch{UserID: 999})
	require.NoError(t, err)
}
