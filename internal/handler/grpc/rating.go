package grpc

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/internal/changelog"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

var ratingUpdateMask = map[protoreflect.Name]string{
	"answers": model.MaskRatingAnswers,
	"comment": model.MaskRatingComment,
}

type RatingServer struct {
	auditv1.UnimplementedRatingServiceServer

	service *service.RatingService
	log     changelog.Recorder
}

func NewRatingServer(s *service.RatingService, log changelog.Recorder) *RatingServer {
	return &RatingServer{service: s, log: log}
}

var recordJSON = protojson.MarshalOptions{UseProtoNames: true}

// record writes the change log of a rating of a call leg; a chat has no history object, so its rating is not logged.
func (s *RatingServer) record(ctx context.Context, action changelog.Action, v *model.RatingView, rating *auditv1.Rating) {
	if v.InteractionType != model.InteractionTypeCall {
		return
	}

	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return
	}

	body, err := recordJSON.Marshal(rating)
	if err != nil {
		slog.Error("marshal the change log of a rating", "id", v.ID, "err", err)

		return
	}

	s.log.Record(ctx, changelog.Event{
		DomainID: sess.DomainID, UserID: sess.UserID, Action: action, CallID: v.InteractionID, Record: json.RawMessage(body),
	})
}

func (s *RatingServer) CreateRating(ctx context.Context, req *auditv1.CreateRatingRequest) (*auditv1.CreateRatingResponse, error) {
	r := req.GetRating()

	scorecardID, err := scorecardID(r.GetScorecard().GetId())
	if err != nil {
		return nil, err
	}

	interactionType := model.InteractionType(toInt16(int32(r.GetInteraction().GetType())))

	interactionID, err := parseUUID("interaction.id", r.GetInteraction().GetId())
	if err != nil {
		return nil, err
	}

	answers, err := answersFromProto(r.GetAnswers())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Create(ctx, &model.Rating{
		ScorecardID: scorecardID, InteractionType: interactionType, InteractionID: interactionID,
		Comment: r.GetComment(), Answers: answers,
	})
	if err != nil {
		return nil, err
	}

	rating := ratingToProto(out)
	s.record(ctx, changelog.Create, out, rating)

	return &auditv1.CreateRatingResponse{Rating: rating}, nil
}

func (s *RatingServer) ReadRating(ctx context.Context, req *auditv1.ReadRatingRequest) (*auditv1.ReadRatingResponse, error) {
	out, err := s.service.Read(ctx, req.GetId())
	if err != nil {
		return nil, err
	}

	return &auditv1.ReadRatingResponse{Rating: ratingToProto(out)}, nil
}

func (s *RatingServer) SearchRatings(ctx context.Context, req *auditv1.SearchRatingsRequest) (*auditv1.SearchRatingsResponse, error) {
	search, err := ratingSearchFromProto(req)
	if err != nil {
		return nil, err
	}

	items, next, err := s.service.Search(ctx, search)
	if err != nil {
		return nil, err
	}

	out := &auditv1.SearchRatingsResponse{Next: next, Items: make([]*auditv1.Rating, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, ratingToProto(it))
	}

	return out, nil
}

func (s *RatingServer) UpdateRating(ctx context.Context, req *auditv1.UpdateRatingRequest) (*auditv1.UpdateRatingResponse, error) {
	mask, err := maskFromProto(req.GetUpdateMask().GetPaths(), (&auditv1.Rating{}).ProtoReflect().Descriptor().Fields(),
		ratingUpdateMask, model.MaskRatingAll, "rating")
	if err != nil {
		return nil, err
	}

	answers, err := answersFromProto(req.GetRating().GetAnswers())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Update(ctx, req.GetId(), &model.Rating{Comment: req.GetRating().GetComment(), Answers: answers}, mask)
	if err != nil {
		return nil, err
	}

	rating := ratingToProto(out)
	s.record(ctx, changelog.Update, out, rating)

	return &auditv1.UpdateRatingResponse{Rating: rating}, nil
}

func (s *RatingServer) DeleteRating(ctx context.Context, req *auditv1.DeleteRatingRequest) (*auditv1.DeleteRatingResponse, error) {
	out, err := s.service.Delete(ctx, req.GetId())
	if err != nil {
		return nil, err
	}

	s.record(ctx, changelog.Delete, out, ratingToProto(out))

	return &auditv1.DeleteRatingResponse{}, nil
}

func parseUUID(field, s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errors.InvalidArgument(field+" must be a non-zero uuid",
			errors.WithID("audit.rating.id_invalid"), errors.WithValue("field", field))
	}

	return id, nil
}

func answersFromProto(in []*auditv1.Answer) ([]model.Answer, error) {
	out := make([]model.Answer, 0, len(in))

	for _, a := range in {
		id, err := parseUUID("answers.criterion_id", a.GetCriterionId())
		if err != nil {
			return nil, err
		}

		ans := model.Answer{CriterionID: id, NA: a.GetNa(), Comment: a.GetComment()}
		if a.GetScore() != nil {
			ans.Score = new(a.GetScore().GetValue())
		}

		out = append(out, ans)
	}

	return out, nil
}

func ratingSearchFromProto(req *auditv1.SearchRatingsRequest) (*model.RatingSearch, error) {
	out := &model.RatingSearch{
		Page: int(req.GetPage()), Size: int(req.GetSize()), Sort: req.GetSort(), Q: req.GetQ(),
		IDs: req.GetIds(), ScorecardIDs: req.GetScorecardIds(), RatedUserIDs: req.GetRatedUserIds(),
	}

	for _, t := range req.GetTypes() {
		out.Types = append(out.Types, model.InteractionType(toInt16(int32(t))))
	}

	for _, s := range req.GetInteractionIds() {
		id, err := parseUUID("interaction_ids", s)
		if err != nil {
			return nil, err
		}

		out.InteractionIDs = append(out.InteractionIDs, id)
	}

	if v := req.GetCreatedAtFrom(); v != 0 {
		out.CreatedAtFrom = time.UnixMilli(v)
	}

	if v := req.GetCreatedAtTo(); v != 0 {
		out.CreatedAtTo = time.UnixMilli(v)
	}

	fields := (&auditv1.Rating{}).ProtoReflect().Descriptor().Fields()

	for _, f := range req.GetFields() {
		for _, name := range strings.FieldsFunc(f, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			fd := fields.ByJSONName(name)
			if fd == nil {
				fd = fields.ByName(protoreflect.Name(name))
			}

			if fd == nil {
				return nil, errors.InvalidArgument("fields: unknown field "+name,
					errors.WithID("audit.rating.field_unknown"), errors.WithValue("field", name))
			}

			out.Fields = append(out.Fields, string(fd.Name()))
		}
	}

	if out.Size > model.MaxItemsPageSize && (slices.Contains(out.Fields, "answers") || slices.Contains(out.Fields, "items")) {
		return nil, errors.InvalidArgument(
			fmt.Sprintf("size must be at most %d when answers or items are requested; read one rating for more", model.MaxItemsPageSize),
			errors.WithID("audit.rating.items_page_size"), errors.WithValue("field", "size"),
		)
	}

	return out, nil
}

func ratingToProto(v *model.RatingView) *auditv1.Rating {
	out := &auditv1.Rating{
		Id:                   v.ID,
		CreatedAt:            v.CreatedAt.UnixMilli(),
		CreatedBy:            lookupToProto(v.Creator),
		UpdatedAt:            v.UpdatedAt.UnixMilli(),
		UpdatedBy:            lookupToProto(v.Updater),
		Scorecard:            lookupToProto(&v.Scorecard),
		ScoreRequired:        wrapperspb.Float(float32(v.ScoreRequired)),
		ScoreOptional:        wrapperspb.Float(float32(v.ScoreOptional)),
		Comment:              v.Comment,
		RatedUser:            lookupToProto(v.RatedUser),
		SelectYesCount:       int64(v.SelectYesCount),
		CriticalCount:        int64(v.CriticalCount),
		InteractionCreatedAt: millis(v.InteractionCreatedAt),
		Interaction: &auditv1.InteractionKey{
			Type: auditv1.InteractionType(v.InteractionType), Id: v.InteractionID.String(),
		},
	}

	for _, a := range v.Answers {
		pa := &auditv1.Answer{
			CriterionId: a.CriterionID.String(), Na: a.NA, Comment: a.Comment,
			UpdatedAt: millis(a.UpdatedAt), UpdatedBy: lookupToProto(v.AnswerUpdaters[a.UpdatedBy]),
		}
		if a.Score != nil {
			pa.Score = wrapperspb.Float(*a.Score)
		}

		out.Answers = append(out.Answers, pa)
	}

	if v.Snapshot != nil {
		out.Items = itemsToProto(v.Snapshot.Items)
	}

	return out
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixMilli()
}
