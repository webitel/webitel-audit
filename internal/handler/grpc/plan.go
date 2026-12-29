package grpc

import (
	"context"
	"math"
	"strings"
	"time"
	"unicode"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

// planUpdateMask maps the Plan fields an update may change to the service mask names.
var planUpdateMask = map[protoreflect.Name]string{
	"name":                  model.PlanMaskName,
	"description":           model.PlanMaskDescription,
	"types":                 model.PlanMaskTypes,
	"priority":              model.PlanMaskPriority,
	"conditions":            model.PlanMaskConditions,
	"volume_percent":        model.PlanMaskVolumePercent,
	"due_in_sec":            model.PlanMaskDueInSec,
	"scorecard":             model.PlanMaskScorecard,
	"allow_other_scorecard": model.PlanMaskAllowOtherScorecard,
	"transcribe":            model.PlanMaskTranscribe,
	"evaluators":            model.PlanMaskEvaluators,
}

// PlanServer implements PlanService.
type PlanServer struct {
	auditv1.UnimplementedPlanServiceServer

	service *service.PlanService
}

func NewPlanServer(s *service.PlanService) *PlanServer {
	return &PlanServer{service: s}
}

// CreatePlan takes every writable field of the plan as sent.
func (s *PlanServer) CreatePlan(ctx context.Context, req *auditv1.CreatePlanRequest) (*auditv1.CreatePlanResponse, error) {
	in, err := planFromProto(req.GetPlan())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Create(ctx, in)
	if err != nil {
		return nil, err
	}

	pb, err := planToProto(out)
	if err != nil {
		return nil, err
	}

	return &auditv1.CreatePlanResponse{Plan: pb}, nil
}

func (s *PlanServer) GetPlan(ctx context.Context, req *auditv1.GetPlanRequest) (*auditv1.GetPlanResponse, error) {
	fields, err := planFieldsFromProto(req.GetFields())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Get(ctx, req.GetId(), fields)
	if err != nil {
		return nil, err
	}

	pb, err := planToProto(out)
	if err != nil {
		return nil, err
	}

	return &auditv1.GetPlanResponse{Plan: pb}, nil
}

func (s *PlanServer) ListPlans(ctx context.Context, req *auditv1.ListPlansRequest) (*auditv1.ListPlansResponse, error) {
	search, err := planSearchFromProto(req)
	if err != nil {
		return nil, err
	}

	items, next, err := s.service.List(ctx, search)
	if err != nil {
		return nil, err
	}

	out := &auditv1.ListPlansResponse{Next: next, Items: make([]*auditv1.Plan, 0, len(items))}

	for _, it := range items {
		pb, err := planToProto(it)
		if err != nil {
			return nil, err
		}

		out.Items = append(out.Items, pb)
	}

	return out, nil
}

func (s *PlanServer) UpdatePlan(ctx context.Context, req *auditv1.UpdatePlanRequest) (*auditv1.UpdatePlanResponse, error) {
	mask, err := planUpdateMaskFromProto(req.GetXJsonMask())
	if err != nil {
		return nil, err
	}

	in, err := planFromProto(req.GetPlan())
	if err != nil {
		return nil, err
	}

	in.ID = req.GetId()

	out, err := s.service.Update(ctx, in, mask)
	if err != nil {
		return nil, err
	}

	pb, err := planToProto(out)
	if err != nil {
		return nil, err
	}

	return &auditv1.UpdatePlanResponse{Plan: pb}, nil
}

func (s *PlanServer) SetPlanEnabled(ctx context.Context, req *auditv1.SetPlanEnabledRequest) (*auditv1.SetPlanEnabledResponse, error) {
	out, err := s.service.SetEnabled(ctx, req.GetId(), req.GetEnabled(), req.GetRemovePending())
	if err != nil {
		return nil, err
	}

	pb, err := planToProto(out)
	if err != nil {
		return nil, err
	}

	return &auditv1.SetPlanEnabledResponse{Plan: pb}, nil
}

func (s *PlanServer) DeletePlan(ctx context.Context, req *auditv1.DeletePlanRequest) (*auditv1.DeletePlanResponse, error) {
	if err := s.service.Delete(ctx, req.GetId()); err != nil {
		return nil, err
	}

	return &auditv1.DeletePlanResponse{}, nil
}

// planUpdateMaskFromProto resolves x_json_mask paths (Plan field names, proto or JSON spelling) to the service mask.
func planUpdateMaskFromProto(paths []string) ([]string, error) {
	return maskFromProto(paths, (&auditv1.Plan{}).ProtoReflect().Descriptor().Fields(), planUpdateMask, model.PlanMaskAll, "plan")
}

func planSearchFromProto(req *auditv1.ListPlansRequest) (*model.PlanSearch, error) {
	out := &model.PlanSearch{
		Page:         int(req.GetPage()),
		Size:         int(req.GetSize()),
		Sort:         req.GetSort(),
		Q:            req.GetQ(),
		IDs:          req.GetIds(),
		ScorecardIDs: req.GetScorecardIds(),
		Enabled:      req.Enabled,
	}

	for _, t := range req.GetTypes() {
		out.Types = append(out.Types, model.InteractionType(toInt16(int32(t))))
	}

	var err error
	if out.Fields, err = planFieldsFromProto(req.GetFields()); err != nil {
		return nil, err
	}

	return out, nil
}

// planFieldsFromProto resolves comma or space separated names, by JSON or proto name of Plan, to proto names.
func planFieldsFromProto(in []string) ([]string, error) {
	fields := (&auditv1.Plan{}).ProtoReflect().Descriptor().Fields()

	var out []string

	for _, f := range in {
		for _, name := range strings.FieldsFunc(f, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			fd := fields.ByJSONName(name)
			if fd == nil {
				fd = fields.ByName(protoreflect.Name(name))
			}

			if fd == nil {
				return nil, errors.InvalidArgument("fields: unknown field "+name,
					errors.WithID("audit.plan.field_unknown"), errors.WithValue("field", name))
			}

			out = append(out, string(fd.Name()))
		}
	}

	return out, nil
}

func planFromProto(p *auditv1.Plan) (*model.Plan, error) {
	out := &model.Plan{
		Name:                p.GetName(),
		Description:         p.GetDescription(),
		Enabled:             p.GetEnabled(),
		Priority:            p.GetPriority(),
		VolumePercent:       toInt16(p.GetVolumePercent()),
		AllowOtherScorecard: p.GetAllowOtherScorecard(),
		Transcribe:          p.GetTranscribe(),
	}

	for _, t := range p.GetTypes() {
		out.Types = append(out.Types, model.InteractionType(toInt16(int32(t))))
	}

	for _, c := range p.GetConditions() {
		cond := model.Condition{Column: c.GetColumn()}

		// A missing value stays empty, and Validate refuses it as invalid JSON.
		if c.GetValue() != nil {
			b, err := protojson.Marshal(c.GetValue())
			if err != nil {
				return nil, errors.InvalidArgument("condition value is not valid JSON",
					errors.WithID("audit.plan.condition_value_invalid"), errors.WithValue("field", "conditions.value"))
			}

			cond.Value = b
		}

		out.Conditions = append(out.Conditions, cond)
	}

	for _, u := range p.GetEvaluators().GetUsers() {
		out.EvaluatorUserIDs = append(out.EvaluatorUserIDs, u.GetId())
	}

	for _, t := range p.GetEvaluators().GetTeams() {
		out.EvaluatorTeamIDs = append(out.EvaluatorTeamIDs, t.GetId())
	}

	if sec := p.GetDueInSec(); sec != 0 {
		out.DueIn = new(time.Duration(sec) * time.Second)
	}

	// An id outside the int column names no scorecard; 0 and below are left to Validate (scorecard is required).
	id := p.GetScorecard().GetId()
	if id > math.MaxInt32 {
		return nil, model.ErrPlanScorecardUnknown
	}

	if id > 0 {
		out.ScorecardID = int32(id)
	}

	return out, nil
}

// planToProto fills evaluators and conditions only when the store loaded them. Evaluators also stay empty when all of
// them were deleted.
func planToProto(v *model.PlanView) (*auditv1.Plan, error) {
	out := &auditv1.Plan{
		Id:                  int64(v.ID),
		CreatedAt:           millis(v.CreatedAt),
		CreatedBy:           lookupToProto(v.Creator),
		UpdatedAt:           millis(v.UpdatedAt),
		UpdatedBy:           lookupToProto(v.Updater),
		Name:                v.Name,
		Description:         v.Description,
		Enabled:             v.Enabled,
		Priority:            v.Priority,
		VolumePercent:       int32(v.VolumePercent),
		Scorecard:           lookupToProto(v.Scorecard),
		AllowOtherScorecard: v.AllowOtherScorecard,
		Transcribe:          v.Transcribe,
		PendingCount:        v.PendingCount,
		OverdueCount:        v.OverdueCount,
		CompletedCount:      v.CompletedCount,
		SkippedCount:        v.SkippedCount,
	}

	if v.EnabledAt != nil {
		out.EnabledAt = millis(*v.EnabledAt)
	}

	for _, t := range v.Types {
		out.Types = append(out.Types, auditv1.InteractionType(t))
	}

	if v.DueIn != nil {
		out.DueInSec = int32(*v.DueIn / time.Second)
	}

	for _, c := range v.Conditions {
		value := &structpb.Value{}
		if err := protojson.Unmarshal(c.Value, value); err != nil {
			return nil, errors.Internal("stored plan condition is not a JSON value", errors.WithCause(err),
				errors.WithID("audit.plan.condition_stored"))
		}

		out.Conditions = append(out.Conditions, &auditv1.Condition{Column: c.Column, Value: value})
	}

	if len(v.EvaluatorUsers) > 0 || len(v.EvaluatorTeams) > 0 {
		out.Evaluators = &auditv1.Evaluators{}

		for _, u := range v.EvaluatorUsers {
			out.Evaluators.Users = append(out.Evaluators.Users, lookupToProto(&u))
		}

		for _, t := range v.EvaluatorTeams {
			out.Evaluators.Teams = append(out.Evaluators.Teams, lookupToProto(&t))
		}
	}

	return out, nil
}
