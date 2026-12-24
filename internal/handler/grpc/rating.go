package grpc

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"go.uber.org/fx"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

var ratingUpdateMask = map[protoreflect.Name]string{
	"answers":        model.MaskRatingAnswers,
	"comment":        model.MaskRatingComment,
	"scorecard":      model.MaskRatingScorecard,
	"interaction_id": model.MaskRatingInteraction,
}

// ratingObjClass is the object class of the rating change log, the same as of the rating rights.
const ratingObjClass = "rating"

type RatingServer struct {
	auditv1.UnimplementedRatingServiceServer

	service *service.RatingService
	// log is nil when the change log is off.
	log *logger.Client
}

type RatingServerParams struct {
	fx.In

	Service *service.RatingService
	Log     *logger.Client `optional:"true"`
}

func NewRatingServer(p RatingServerParams) *RatingServer {
	return &RatingServer{service: p.Service, log: p.Log}
}

var recordJSON = protojson.MarshalOptions{UseProtoNames: true}

// record sends the change log of a rating and only logs a failure.
func (s *RatingServer) record(ctx context.Context, action logger.Action, rating *auditv1.Rating) {
	sess, ok := auth.SessionFromContext(ctx)
	if s.log == nil || !ok {
		return
	}

	var body any

	if action != logger.DeleteAction {
		b, err := recordJSON.Marshal(rating)
		if err != nil {
			slog.ErrorContext(ctx, "marshal the change log of a rating", "id", rating.GetId(), "err", err)

			return
		}

		body = json.RawMessage(b)
	}

	msg := logger.NewMessage(sess.UserID, clientIP(ctx), action, strconv.FormatInt(rating.GetId(), 10), body)

	// Sent synchronously, go-kit has no background send yet; switch when it has
	if _, err := s.log.Send(ctx, sess.DomainID, ratingObjClass, msg); err != nil {
		slog.ErrorContext(ctx, "send the change log of a rating", "id", rating.GetId(), "action", action, "err", err)
	}
}

// clientIP is the caller's address as the gateway passes it (x-real-ip, x-forwarded-for), else the peer's; the logger
// refuses a message without one.
func clientIP(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		for _, key := range []string{"x-real-ip", "x-forwarded-for"} {
			v := md.Get(key)
			if len(v) == 0 {
				continue
			}

			if ip, _, _ := strings.Cut(v[0], ","); strings.TrimSpace(ip) != "" {
				return strings.TrimSpace(ip)
			}
		}
	}

	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		if host, _, err := net.SplitHostPort(p.Addr.String()); err == nil && host != "" {
			return host
		}
	}

	return "0.0.0.0"
}

func (s *RatingServer) CreateRating(ctx context.Context, req *auditv1.CreateRatingRequest) (*auditv1.CreateRatingResponse, error) {
	r := req.GetRating()

	scorecardID, err := scorecardID(r.GetScorecard().GetId())
	if err != nil {
		return nil, err
	}

	answers, err := answersFromProto(r.GetAnswers())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Create(ctx, &model.Rating{
		ScorecardID: scorecardID, InteractionID: r.GetInteractionId(), Comment: r.GetComment(), Answers: answers,
	})
	if err != nil {
		return nil, err
	}

	rating := ratingToProto(out)
	s.record(ctx, logger.CreateAction, rating)

	return &auditv1.CreateRatingResponse{Rating: rating}, nil
}

func (s *RatingServer) GetRating(ctx context.Context, req *auditv1.GetRatingRequest) (*auditv1.GetRatingResponse, error) {
	fields, err := ratingFieldsFromProto(req.GetFields())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Get(ctx, req.GetId(), fields)
	if err != nil {
		return nil, err
	}

	return &auditv1.GetRatingResponse{Rating: ratingToProto(out)}, nil
}

func (s *RatingServer) ListRatings(ctx context.Context, req *auditv1.ListRatingsRequest) (*auditv1.ListRatingsResponse, error) {
	search, err := ratingSearchFromProto(req)
	if err != nil {
		return nil, err
	}

	items, next, err := s.service.List(ctx, search)
	if err != nil {
		return nil, err
	}

	out := &auditv1.ListRatingsResponse{Next: next, Items: make([]*auditv1.Rating, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, ratingToProto(it))
	}

	return out, nil
}

func (s *RatingServer) UpdateRating(ctx context.Context, req *auditv1.UpdateRatingRequest) (*auditv1.UpdateRatingResponse, error) {
	mask, err := maskFromProto(req.GetXJsonMask(), (&auditv1.Rating{}).ProtoReflect().Descriptor().Fields(),
		ratingUpdateMask, model.MaskRatingAll, "rating")
	if err != nil {
		return nil, err
	}

	// Immutable fields alone change nothing.
	if !slices.ContainsFunc(mask, func(m string) bool { return slices.Contains(model.MaskRatingAll, m) }) {
		return nil, errors.InvalidArgument("mask names no field to change", errors.WithID("audit.rating.mask_required"))
	}

	r := req.GetRating()

	answers, err := answersFromProto(r.GetAnswers())
	if err != nil {
		return nil, err
	}

	// An id outside the int column matches no stored scorecard.
	scorecard := int32(-1)
	if id := r.GetScorecard().GetId(); id >= 0 && id <= math.MaxInt32 {
		scorecard = int32(id)
	}

	out, err := s.service.Update(ctx, req.GetId(), &model.Rating{
		ScorecardID: scorecard, InteractionID: r.GetInteractionId(), Comment: r.GetComment(), Answers: answers,
	}, mask)
	if err != nil {
		return nil, err
	}

	rating := ratingToProto(out)
	s.record(ctx, logger.UpdateAction, rating)

	return &auditv1.UpdateRatingResponse{Rating: rating}, nil
}

func (s *RatingServer) DeleteRating(ctx context.Context, req *auditv1.DeleteRatingRequest) (*auditv1.DeleteRatingResponse, error) {
	out, err := s.service.Delete(ctx, req.GetId())
	if err != nil {
		return nil, err
	}

	s.record(ctx, logger.DeleteAction, ratingToProto(out))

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

		ans := model.Answer{CriterionID: id, Comment: a.GetComment()}

		switch v := a.GetValue().(type) {
		case *auditv1.Answer_Score:
			ans.Score = new(v.Score)
		case *auditv1.Answer_OptionId:
			if ans.OptionID, err = parseUUID("answers.option_id", v.OptionId); err != nil {
				return nil, err
			}
		case *auditv1.Answer_Yes:
			ans.Yes = new(v.Yes)
		case *auditv1.Answer_Na:
			ans.NA = v.Na
		}

		out = append(out, ans)
	}

	return out, nil
}

func ratingSearchFromProto(req *auditv1.ListRatingsRequest) (*model.RatingSearch, error) {
	out := &model.RatingSearch{
		Page: int(req.GetPage()), Size: int(req.GetSize()), Sort: req.GetSort(), Q: req.GetQ(),
		IDs: req.GetIds(), InteractionIDs: req.GetInteractionIds(), ScorecardIDs: req.GetScorecardIds(),
		RatedUserIDs: req.GetRatedUserIds(),
	}

	if r := req.GetCreatedAt(); r != nil {
		if r.From != nil {
			out.CreatedAtFrom = time.UnixMilli(r.GetFrom())
		}

		if r.To != nil {
			out.CreatedAtTo = time.UnixMilli(r.GetTo())
		}
	}

	var err error
	if out.Fields, err = ratingFieldsFromProto(req.GetFields()); err != nil {
		return nil, err
	}

	if out.Size > model.MaxItemsPageSize && (slices.Contains(out.Fields, "answers") || slices.Contains(out.Fields, "items")) {
		return nil, errors.InvalidArgument(
			fmt.Sprintf("size must be at most %d when answers or items are requested; read one rating for more", model.MaxItemsPageSize),
			errors.WithID("audit.rating.items_page_size"), errors.WithValue("field", "size"),
		)
	}

	return out, nil
}

// ratingFieldsFromProto resolves comma or space separated names, by JSON or proto name of Rating, to proto names.
func ratingFieldsFromProto(in []string) ([]string, error) {
	fields := (&auditv1.Rating{}).ProtoReflect().Descriptor().Fields()

	var out []string

	for _, f := range in {
		for _, name := range strings.FieldsFunc(f, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			fd := fields.ByJSONName(name)
			if fd == nil {
				fd = fields.ByName(protoreflect.Name(name))
			}

			if fd == nil {
				return nil, errors.InvalidArgument("fields: unknown field "+name,
					errors.WithID("audit.rating.field_unknown"), errors.WithValue("field", name))
			}

			out = append(out, string(fd.Name()))
		}
	}

	return out, nil
}

func ratingToProto(v *model.RatingView) *auditv1.Rating {
	out := &auditv1.Rating{
		Id:                v.ID,
		CreatedAt:         v.CreatedAt.UnixMilli(),
		CreatedBy:         lookupToProto(v.Creator),
		UpdatedAt:         v.UpdatedAt.UnixMilli(),
		UpdatedBy:         lookupToProto(v.Updater),
		Scorecard:         lookupToProto(&v.Scorecard),
		ScoreRequired:     float32Ptr(v.ScoreRequired),
		ScoreRequiredUnit: auditv1.ScoreUnit(v.ScoreRequiredUnit),
		ScoreOptional:     float32Ptr(v.ScoreOptional),
		ScoreOptionalUnit: auditv1.ScoreUnit(v.ScoreOptionalUnit),
		Comment:           v.Comment,
		RatedUser:         lookupToProto(v.RatedUser),
		SelectYesCount:    int64(v.SelectYesCount),
		CriticalCount:     int64(v.CriticalCount),
		InteractionId:     v.InteractionID,
	}

	for _, a := range v.Answers {
		pa := &auditv1.Answer{
			CriterionId: a.CriterionID.String(), Comment: a.Comment,
			UpdatedAt: millis(a.UpdatedAt), UpdatedBy: lookupToProto(v.AnswerUpdaters[a.UpdatedBy]),
		}

		switch {
		case a.NA:
			pa.Value = &auditv1.Answer_Na{Na: true}
		case a.OptionID != uuid.Nil:
			pa.Value = &auditv1.Answer_OptionId{OptionId: a.OptionID.String()}
		case a.Yes != nil:
			pa.Value = &auditv1.Answer_Yes{Yes: *a.Yes}
		case a.Score != nil:
			pa.Value = &auditv1.Answer_Score{Score: *a.Score}
		}

		out.Answers = append(out.Answers, pa)
	}

	if v.Snapshot != nil {
		out.Items = itemsToProto(v.Snapshot.Items)
	}

	return out
}

func float32Ptr(v *float64) *float32 {
	if v == nil {
		return nil
	}

	return new(float32(*v))
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixMilli()
}
