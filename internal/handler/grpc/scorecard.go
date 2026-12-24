package grpc

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

// updateMask maps the Scorecard fields an update may change to the service mask names.
var updateMask = map[protoreflect.Name]string{
	"name":        model.ScorecardMaskName,
	"description": model.ScorecardMaskDescription,
	"enabled":     model.ScorecardMaskEnabled,
	"types":       model.ScorecardMaskTypes,
	"teams":       model.ScorecardMaskTeams,
	"items":       model.ScorecardMaskItems,
}

// ScorecardServer implements ScorecardService.
type ScorecardServer struct {
	auditv1.UnimplementedScorecardServiceServer

	service *service.ScorecardService
}

func NewScorecardServer(s *service.ScorecardService) *ScorecardServer {
	return &ScorecardServer{service: s}
}

// CreateScorecard takes every writable field of the scorecard as sent.
func (s *ScorecardServer) CreateScorecard(ctx context.Context, req *auditv1.CreateScorecardRequest) (*auditv1.CreateScorecardResponse, error) {
	in, err := scorecardFromProto(req.GetScorecard())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Create(ctx, in)
	if err != nil {
		return nil, err
	}

	return &auditv1.CreateScorecardResponse{Scorecard: scorecardToProto(out)}, nil
}

func (s *ScorecardServer) ReadScorecard(ctx context.Context, req *auditv1.ReadScorecardRequest) (*auditv1.ReadScorecardResponse, error) {
	id, err := scorecardID(req.GetId())
	if err != nil {
		return nil, err
	}

	out, err := s.service.Read(ctx, id)
	if err != nil {
		return nil, err
	}

	return &auditv1.ReadScorecardResponse{Scorecard: scorecardToProto(out)}, nil
}

func (s *ScorecardServer) SearchScorecards(ctx context.Context, req *auditv1.SearchScorecardsRequest) (*auditv1.SearchScorecardsResponse, error) {
	search, err := searchFromProto(req)
	if err != nil {
		return nil, err
	}

	items, next, err := s.service.Search(ctx, search)
	if err != nil {
		return nil, err
	}

	out := &auditv1.SearchScorecardsResponse{Next: next, Items: make([]*auditv1.Scorecard, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, scorecardToProto(it))
	}

	return out, nil
}

func (s *ScorecardServer) UpdateScorecard(ctx context.Context, req *auditv1.UpdateScorecardRequest) (*auditv1.UpdateScorecardResponse, error) {
	id, err := scorecardID(req.GetId())
	if err != nil {
		return nil, err
	}

	mask, err := updateMaskFromProto(req.GetUpdateMask().GetPaths())
	if err != nil {
		return nil, err
	}

	in, err := scorecardFromProto(req.GetScorecard())
	if err != nil {
		return nil, err
	}

	in.ID = id

	out, err := s.service.Update(ctx, in, mask)
	if err != nil {
		return nil, err
	}

	return &auditv1.UpdateScorecardResponse{Scorecard: scorecardToProto(out)}, nil
}

func (s *ScorecardServer) DeleteScorecard(ctx context.Context, req *auditv1.DeleteScorecardRequest) (*auditv1.DeleteScorecardResponse, error) {
	id, err := scorecardID(req.GetId())
	if err != nil {
		return nil, err
	}

	if err := s.service.Delete(ctx, id); err != nil {
		return nil, err
	}

	return &auditv1.DeleteScorecardResponse{}, nil
}

// scorecardID narrows an API id to the int column: an id outside it names no scorecard.
func scorecardID(id int64) (int32, error) {
	if id <= 0 || id > math.MaxInt32 {
		return 0, errors.NotFound("scorecard not found", errors.WithID("audit.scorecard.not_found"))
	}

	return int32(id), nil
}

// updateMaskFromProto resolves update_mask paths (Scorecard field names, proto or JSON spelling) to the service
// mask. "*" is every field; an empty mask and any other path, nested ones included, are rejected.
func updateMaskFromProto(paths []string) ([]string, error) {
	return maskFromProto(paths, (&auditv1.Scorecard{}).ProtoReflect().Descriptor().Fields(), updateMask, model.ScorecardMaskAll, "scorecard")
}

// maskFromProto resolves mask paths, by their root ("answers.[0].score" is "answers"), to the model mask names; "*" is all.
// An output-only field is ignored; a mask with no field to change or an unknown field is InvalidArgument with id audit.<entity>.mask_*.
func maskFromProto(
	paths []string, fields protoreflect.FieldDescriptors, names map[protoreflect.Name]string, all []string, entity string,
) ([]string, error) {
	var (
		mask []string
		star bool
	)

	for _, path := range paths {
		if path == "*" {
			star = true

			continue
		}

		root, _, _ := strings.Cut(path, ".")

		fd := fields.ByJSONName(root)
		if fd == nil {
			fd = fields.ByName(protoreflect.Name(root))
		}

		if fd == nil {
			return nil, errors.InvalidArgument("mask: unknown field "+path,
				errors.WithID("audit."+entity+".mask_unknown"), errors.WithValue("field", path))
		}

		if name := names[fd.Name()]; name != "" && !slices.Contains(mask, name) {
			mask = append(mask, name)
		}
	}

	if star {
		return slices.Clone(all), nil
	}

	if len(mask) == 0 {
		return nil, errors.InvalidArgument("mask names no field to change", errors.WithID("audit."+entity+".mask_required"))
	}

	return mask, nil
}

// searchFromProto resolves fields, by JSON or proto name of Scorecard, to the store names
// and refuses a name that is not a Scorecard field, or a page above MaxItemsPageSize that asks for items.
func searchFromProto(req *auditv1.SearchScorecardsRequest) (*model.ScorecardSearch, error) {
	out := &model.ScorecardSearch{
		Page:     int(req.GetPage()),
		Size:     int(req.GetSize()),
		Sort:     req.GetSort(),
		Q:        req.GetQ(),
		IDs:      req.GetIds(),
		TeamIDs:  req.GetTeamIds(),
		Enabled:  req.Enabled,
		Editable: req.Editable,
		UserID:   req.GetUserId(),
	}

	formFields := (&auditv1.Scorecard{}).ProtoReflect().Descriptor().Fields()

	for _, f := range req.GetFields() {
		for _, name := range strings.FieldsFunc(f, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			fd := formFields.ByJSONName(name)
			if fd == nil {
				fd = formFields.ByName(protoreflect.Name(name))
			}

			if fd == nil {
				return nil, errors.InvalidArgument("fields: unknown field "+name,
					errors.WithID("audit.scorecard.field_unknown"), errors.WithValue("field", name))
			}

			out.Fields = append(out.Fields, string(fd.Name()))
		}
	}

	// A size of 0 or less means the default page (10), within the cap.
	if out.Size > model.MaxItemsPageSize && slices.Contains(out.Fields, "items") {
		return nil, errors.InvalidArgument(
			fmt.Sprintf("size must be at most %d when items are requested; read one scorecard for more", model.MaxItemsPageSize),
			errors.WithID("audit.scorecard.items_page_size"), errors.WithValue("field", "size"),
		)
	}

	for _, t := range req.GetTypes() {
		out.Types = append(out.Types, model.InteractionType(toInt16(int32(t))))
	}

	return out, nil
}

func scorecardFromProto(sc *auditv1.Scorecard) (*model.Scorecard, error) {
	out := &model.Scorecard{
		Name: sc.GetName(), Description: sc.GetDescription(), Enabled: sc.GetEnabled(),
	}

	for _, t := range sc.GetTypes() {
		out.Types = append(out.Types, model.InteractionType(toInt16(int32(t))))
	}

	for _, t := range sc.GetTeams() {
		out.TeamIDs = append(out.TeamIDs, t.GetId())
	}

	for _, it := range sc.GetItems() {
		switch kind := it.GetKind().(type) {
		case *auditv1.Item_Criterion:
			c, err := criterionFromProto(kind.Criterion)
			if err != nil {
				return nil, err
			}

			out.Items = append(out.Items, model.Item{Criterion: &c})
		case *auditv1.Item_Group:
			g, err := groupFromProto(kind.Group)
			if err != nil {
				return nil, err
			}

			out.Items = append(out.Items, model.Item{Group: g})
		default:
			return nil, errors.InvalidArgument("items: an item needs a criterion or a group",
				errors.WithID("audit.scorecard.item"), errors.WithValue("field", "items"))
		}
	}

	return out, nil
}

func groupFromProto(g *auditv1.Group) (*model.Group, error) {
	id, err := parseID("items.group.id", g.GetId())
	if err != nil {
		return nil, err
	}

	out := &model.Group{ID: id, Name: g.GetName()}

	for _, q := range g.GetCriteria() {
		c, err := criterionFromProto(q)
		if err != nil {
			return nil, err
		}

		out.Criteria = append(out.Criteria, c)
	}

	return out, nil
}

// criterionFromProto maps the kind oneof to the flat model: Score, Choice and Yes are the criterion types
// SCORE, OPTION and YES of the database.
func criterionFromProto(q *auditv1.Criterion) (model.Criterion, error) {
	id, err := parseID("criterion.id", q.GetId())
	if err != nil {
		return model.Criterion{}, err
	}

	out := model.Criterion{ID: id, Text: q.GetText(), Description: q.GetDescription(), AllowNA: q.GetAllowNa()}

	switch kind := q.GetKind().(type) {
	case *auditv1.Criterion_Score:
		out.Type = model.CriterionTypeScore
		out.Required, out.Weight = kind.Score.GetRequired(), kind.Score.GetWeight()
		out.Min = toInt16(kind.Score.GetScale().GetFirst())
		out.Max = toInt16(kind.Score.GetScale().GetLast())

		// A threshold is what makes the comment required; without it the comment is optional.
		if kind.Score.CommentThreshold != nil {
			threshold := toInt16(kind.Score.GetCommentThreshold())
			out.CommentRequired, out.CommentThreshold = true, &threshold
		}
	case *auditv1.Criterion_Choice:
		out.Type = model.CriterionTypeChoice
		out.Required, out.Weight = kind.Choice.GetRequired(), kind.Choice.GetWeight()

		for _, o := range kind.Choice.GetOptions() {
			oid, err := parseID("criterion.choice.options.id", o.GetId())
			if err != nil {
				return model.Criterion{}, err
			}

			out.Options = append(out.Options, model.Option{
				ID: oid, Name: o.GetName(), Score: o.GetScore(), CommentRequired: o.GetCommentRequired(),
			})
		}
	case *auditv1.Criterion_Yes:
		out.Type = model.CriterionTypeYes
		out.Weight = 1
		out.Critical = kind.Yes.GetCritical()
		out.CommentRequired = kind.Yes.GetCommentRequired()
	default:
		return model.Criterion{}, errors.InvalidArgument("criterion: kind is required (score, choice or yes)",
			errors.WithID("audit.scorecard.criterion.type"), errors.WithValue("field", "criterion.kind"))
	}

	return out, nil
}

// uuidLen is the length of the canonical uuid text; uuid.Parse also takes other spellings.
const uuidLen = 36

// parseID reads an id a client sent: empty is a new row (Normalize issues the uuid), otherwise the canonical uuid
// of an existing row. The zero uuid is refused: it would read as "new row".
func parseID(field, s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}

	id, err := uuid.Parse(s)
	if err != nil || len(s) != uuidLen || id == uuid.Nil {
		return uuid.Nil, errors.InvalidArgument(field+" must be empty or a uuid",
			errors.WithID("audit.scorecard.id_invalid"), errors.WithValue("field", field))
	}

	return id, nil
}

// toInt16 clamps, so an out-of-range value still fails model validation instead of wrapping around.
func toInt16(v int32) int16 {
	return int16(min(max(v, math.MinInt16), math.MaxInt16))
}

func scorecardToProto(v *model.ScorecardView) *auditv1.Scorecard {
	out := &auditv1.Scorecard{
		Id:          int64(v.ID),
		CreatedAt:   v.CreatedAt.UnixMilli(),
		CreatedBy:   lookupToProto(v.Creator),
		UpdatedAt:   v.UpdatedAt.UnixMilli(),
		UpdatedBy:   lookupToProto(v.Updater),
		Name:        v.Name,
		Description: v.Description,
		Enabled:     v.Enabled,
		Editable:    v.Editable,
	}

	for _, t := range v.Types {
		out.Types = append(out.Types, auditv1.InteractionType(t))
	}

	for _, t := range v.Teams {
		out.Teams = append(out.Teams, lookupToProto(&t))
	}

	out.Items = itemsToProto(v.Items)

	return out
}

func itemsToProto(items []model.Item) []*auditv1.Item {
	var out []*auditv1.Item

	for _, it := range items {
		if it.Criterion != nil {
			out = append(out, &auditv1.Item{Kind: &auditv1.Item_Criterion{Criterion: criterionToProto(it.Criterion)}})
		}

		g := it.Group
		if g == nil {
			continue
		}

		pg := &auditv1.Group{Id: g.ID.String(), Name: g.Name}
		for i := range g.Criteria {
			pg.Criteria = append(pg.Criteria, criterionToProto(&g.Criteria[i]))
		}

		out = append(out, &auditv1.Item{Kind: &auditv1.Item_Group{Group: pg}})
	}

	return out
}

func criterionToProto(c *model.Criterion) *auditv1.Criterion {
	out := &auditv1.Criterion{Id: c.ID.String(), Text: c.Text, Description: c.Description, AllowNa: c.AllowNA}

	switch c.Type {
	case model.CriterionTypeScore:
		score := &auditv1.Score{
			Scale:    &auditv1.ScoreRange{First: int32(c.Min), Last: int32(c.Max)},
			Required: c.Required, Weight: c.Weight,
		}
		if c.CommentThreshold != nil {
			score.CommentThreshold = new(int32(*c.CommentThreshold))
		}

		out.Kind = &auditv1.Criterion_Score{Score: score}
	case model.CriterionTypeChoice:
		choice := &auditv1.Choice{Required: c.Required, Weight: c.Weight}
		for _, o := range c.Options {
			choice.Options = append(choice.Options, &auditv1.Option{
				Id: o.ID.String(), Name: o.Name, Score: o.Score, CommentRequired: o.CommentRequired,
			})
		}

		out.Kind = &auditv1.Criterion_Choice{Choice: choice}
	case model.CriterionTypeYes:
		out.Kind = &auditv1.Criterion_Yes{Yes: &auditv1.Yes{Critical: c.Critical, CommentRequired: c.CommentRequired}}
	}

	return out
}

func lookupToProto(l *model.Lookup) *auditv1.Lookup {
	if l == nil {
		return nil
	}

	return &auditv1.Lookup{Id: l.ID, Name: l.Name}
}
