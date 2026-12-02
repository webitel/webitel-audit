package model

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

// CriterionType is the answer kind of a criterion; numbers match engine AuditQuestionType.
type CriterionType int16

const (
	CriterionTypeScore  CriterionType = 1
	CriterionTypeChoice CriterionType = 2
	CriterionTypeYes    CriterionType = 3
)

type InteractionType int16

const (
	InteractionTypeCall  InteractionType = 1
	InteractionTypeChat  InteractionType = 2
	InteractionTypeEmail InteractionType = 3
)

// Scale and weight limits of a criterion.
const (
	ScoreMin  = -15
	ScoreMax  = 15
	WeightMin = 1
	WeightMax = 10
)

const (
	MaxCriteria          = 500
	MaxOptions           = 50
	MaxGroups            = 100
	MaxTextLen           = 2000
	MaxCriterionDescrLen = 10000
	MaxOptionNameLen     = 256 // same as a group name
	// MaxItemsPageSize caps a search page that loads items: one response holds up to size x 500 criteria x 50 options.
	MaxItemsPageSize = 50
)

// Fields of an update mask.
const (
	MaskName        = "name"
	MaskDescription = "description"
	MaskEnabled     = "enabled"
	MaskTypes       = "types"
	MaskTeams       = "teams"
	MaskItems       = "items"
)

// MaskAll lists every field an update can change.
var MaskAll = []string{MaskName, MaskDescription, MaskEnabled, MaskTypes, MaskTeams, MaskItems}

// FailedPrecondition, not PermissionDenied: the caller has the right, the state of the scorecard refuses the change.
var ErrNotEditable = errors.New("scorecard has evaluations, its structure cannot be changed",
	errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.scorecard.not_editable"))

type Scorecard struct {
	ID          int32
	DomainID    int64
	Name        string
	Description string
	Enabled     bool
	// Editable is false once the form was used;
	Editable bool
	Types    []InteractionType
	TeamIDs  []int64
	// Items is the form in display order: loose criteria and groups (a group holds its criteria).
	Items     []Item
	CreatedAt time.Time
	CreatedBy int64
	UpdatedAt time.Time
	UpdatedBy int64
}

// Item is one top-level entry of a form: exactly one of Criterion and Group is set.
type Item struct {
	Criterion *Criterion
	Group     *Group
}

// Group holds criteria; groups do not nest.
type Group struct {
	ID       uuid.UUID
	Name     string
	Criteria []Criterion
}

// Criterion is one evaluated point of a scorecard.
type Criterion struct {
	ID          uuid.UUID
	Type        CriterionType
	Text        string
	Description string
	Required    bool
	Critical    bool
	AllowNA     bool
	// Min and Max bound the scale of a Score criterion (scale.first and scale.last in the API); zero for other types.
	Min    int16
	Max    int16
	Weight float64
	// CommentRequired asks the evaluator for a comment; for Score only when the score is <= CommentThreshold.
	CommentRequired bool
	// CommentThreshold is set only for a Score criterion that requires a comment.
	CommentThreshold *int16
	// Options of a Choice criterion in display order; empty for other types.
	Options []Option
}

// Option is one answer of a Choice criterion.
type Option struct {
	ID              uuid.UUID
	Name            string
	Score           float32
	CommentRequired bool
}

// Criteria returns every criterion of the form in display order, the grouped ones in place of their group.
func (s *Scorecard) Criteria() []*Criterion {
	var out []*Criterion

	for _, it := range s.Items {
		if it.Criterion != nil {
			out = append(out, it.Criterion)

			continue
		}

		if it.Group == nil {
			continue
		}

		for i := range it.Group.Criteria {
			out = append(out, &it.Group.Criteria[i])
		}
	}

	return out
}

func (s *Scorecard) groups() []*Group {
	var out []*Group

	for _, it := range s.Items {
		if it.Group != nil {
			out = append(out, it.Group)
		}
	}

	return out
}

func (c *Criterion) MaxScore() float64 {
	switch c.Type {
	case CriterionTypeScore:
		return float64(c.Max) * c.Weight
	case CriterionTypeChoice:
		if len(c.Options) == 0 {
			return 0
		}

		best := c.Options[0].Score
		for _, o := range c.Options {
			best = max(best, o.Score)
		}

		return float64(best) * c.Weight
	case CriterionTypeYes:
	}

	return 0
}

func (s *Scorecard) Clone() Scorecard {
	out := *s
	out.Types = slices.Clone(s.Types)
	out.TeamIDs = slices.Clone(s.TeamIDs)
	out.Items = make([]Item, len(s.Items))

	for i, it := range s.Items {
		if it.Criterion != nil {
			c := it.Criterion.clone()
			out.Items[i].Criterion = &c
		}

		if it.Group == nil {
			continue
		}

		g := *it.Group
		g.Criteria = make([]Criterion, len(it.Group.Criteria))

		for j := range it.Group.Criteria {
			g.Criteria[j] = it.Group.Criteria[j].clone()
		}

		out.Items[i].Group = &g
	}

	return out
}

// Merge copies the mask fields of in to s; unknown names are skipped. Items replace the whole structure:
// a group or criterion missing from in.Items is deleted on save.
func (s *Scorecard) Merge(in *Scorecard, mask []string) {
	for _, name := range mask {
		switch name {
		case MaskName:
			s.Name = in.Name
		case MaskDescription:
			s.Description = in.Description
		case MaskEnabled:
			s.Enabled = in.Enabled
		case MaskTypes:
			s.Types = in.Types
		case MaskTeams:
			s.TeamIDs = in.TeamIDs
		case MaskItems:
			s.Items = in.Items
		}
	}
}

func (c *Criterion) clone() Criterion {
	out := *c
	out.Options = slices.Clone(c.Options)

	if c.CommentThreshold != nil {
		v := *c.CommentThreshold
		out.CommentThreshold = &v
	}

	return out
}

// Normalize trims names, issues missing ids and sets weight 1 and not required for Say "Yes".
func (s *Scorecard) Normalize() {
	s.Name = strings.TrimSpace(s.Name)

	slices.Sort(s.Types)

	for _, g := range s.groups() {
		g.Name = strings.TrimSpace(g.Name)

		if g.ID == uuid.Nil {
			g.ID = uuid.New()
		}
	}

	for _, c := range s.Criteria() {
		c.normalize()
	}
}

func (c *Criterion) normalize() {
	c.Text = strings.TrimSpace(c.Text)

	if c.ID == uuid.Nil {
		c.ID = uuid.New()
	}

	if c.Type == CriterionTypeYes {
		c.Weight = 1
		c.Required = false

		if c.Critical {
			c.CommentRequired = true
		}
	}

	for j := range c.Options {
		o := &c.Options[j]
		o.Name = strings.TrimSpace(o.Name)

		if o.ID == uuid.Nil {
			o.ID = uuid.New()
		}
	}
}

// Validate checks a normalized scorecard and returns an InvalidArgument error with id
// audit.scorecard.<reason> for the first broken rule. The API checks the static limits too (protovalidate);
// these are the defense for every other caller and the rules across fields.
func (s *Scorecard) Validate() error {
	if n := utf8.RuneCountInString(s.Name); n < 3 || n > 256 {
		return invalid("name", "name must be 3 to 256 characters")
	}

	if utf8.RuneCountInString(s.Description) > 516 {
		return invalid("description", "description must be at most 516 characters")
	}

	if len(s.Types) == 0 {
		return invalid("types", "at least one interaction type is required")
	}

	seenTypes := make(map[InteractionType]bool)

	for _, t := range s.Types {
		if t < InteractionTypeCall || t > InteractionTypeEmail {
			return invalid("types", fmt.Sprintf("unknown interaction type %d", t))
		}

		if seenTypes[t] {
			return invalid("types", fmt.Sprintf("duplicate interaction type %d", t))
		}

		seenTypes[t] = true
	}

	for _, it := range s.Items {
		if (it.Criterion == nil) == (it.Group == nil) {
			return invalid("item", "an item holds either a criterion or a group")
		}
	}

	criteria, groups := s.Criteria(), s.groups()
	if len(criteria) > MaxCriteria || len(groups) > MaxGroups {
		return invalid("too_many", fmt.Sprintf("a form takes at most %d criteria and %d groups", MaxCriteria, MaxGroups))
	}

	seenIDs := make(map[uuid.UUID]bool)
	groupNames := make(map[string]bool)

	for _, g := range groups {
		if seenIDs[g.ID] {
			return invalid("duplicate_id", "duplicate id "+g.ID.String())
		}

		seenIDs[g.ID] = true

		if g.Name == "" {
			return invalid("group.name", "group name is required")
		}

		if utf8.RuneCountInString(g.Name) > 256 {
			return invalid("group.name", "group name must be at most 256 characters")
		}

		// Group names are unique within a form, case-sensitive.
		if groupNames[g.Name] {
			return invalid("group.name_duplicate", "duplicate group name "+g.Name)
		}

		groupNames[g.Name] = true
	}

	hasScoredRequired := false

	for i, c := range criteria {
		if err := c.validate(seenIDs); err != nil {
			return errors.Wrap(err, errors.PrependMessage(fmt.Sprintf("criterion %d", i+1)))
		}

		hasScoredRequired = hasScoredRequired || (c.Required && c.MaxScore() > 0)
	}

	// Confluence «Е2. Scorecards», US_2.16: an enabled form needs a required Score/Choice criterion with max > 0.
	if s.Enabled && !hasScoredRequired {
		return invalid("no_required_criterion", "add at least one required criterion with a maximum score above 0")
	}

	return nil
}

// validate checks one criterion; seenIDs holds every id met so far.
func (c *Criterion) validate(seenIDs map[uuid.UUID]bool) error {
	if seenIDs[c.ID] {
		return invalid("duplicate_id", "duplicate id "+c.ID.String())
	}

	seenIDs[c.ID] = true

	if c.Text == "" {
		return invalid("criterion.text", "text is required")
	}

	if utf8.RuneCountInString(c.Text) > MaxTextLen {
		return invalid("criterion.text", fmt.Sprintf("text must be at most %d characters", MaxTextLen))
	}

	if utf8.RuneCountInString(c.Description) > MaxCriterionDescrLen {
		return invalid("criterion.description", fmt.Sprintf("description must be at most %d characters", MaxCriterionDescrLen))
	}

	if math.IsNaN(c.Weight) || math.IsInf(c.Weight, 0) {
		return invalid("criterion.weight", "weight must be a finite number")
	}

	// Confluence «Е2. Scorecards», US_2.10: weight 1..10 with at most two decimals.
	if c.Weight < WeightMin || c.Weight > WeightMax || math.Abs(c.Weight*100-math.Round(c.Weight*100)) > 1e-9 {
		return invalid("criterion.weight", "weight must be 1 to 10 with at most two decimals")
	}

	switch c.Type {
	case CriterionTypeScore:
		// Confluence «Е2. Scorecards», US_2.7: score range -15..15 with max >= 0.
		if c.Min < ScoreMin || c.Max > ScoreMax || c.Min > c.Max || c.Max < 0 {
			return invalid("criterion.score_range", "score range must satisfy -15 <= min <= max <= 15 and max >= 0")
		}

		// Confluence «Е2. Scorecards», US_2.11: a Score criterion requires a comment at or below its threshold.
		if c.CommentRequired && c.CommentThreshold == nil {
			return invalid("criterion.comment_threshold", "comment threshold is required")
		}

		if t := c.CommentThreshold; t != nil && (*t < c.Min || *t > c.Max) {
			return invalid("criterion.comment_threshold", "comment threshold must be within the score range")
		}
	case CriterionTypeChoice:
		if len(c.Options) == 0 {
			return invalid("criterion.options", "at least one option is required")
		}

		if len(c.Options) > MaxOptions {
			return invalid("criterion.options", fmt.Sprintf("a criterion takes at most %d options", MaxOptions))
		}

		hasNonNegative := false

		for _, o := range c.Options {
			if seenIDs[o.ID] {
				return invalid("duplicate_id", "duplicate id "+o.ID.String())
			}

			seenIDs[o.ID] = true

			if o.Name == "" {
				return invalid("criterion.option_name", "option name is required")
			}

			if utf8.RuneCountInString(o.Name) > MaxOptionNameLen {
				return invalid("criterion.option_name", fmt.Sprintf("option name must be at most %d characters", MaxOptionNameLen))
			}

			if math.IsNaN(float64(o.Score)) || o.Score < ScoreMin || o.Score > ScoreMax {
				return invalid("criterion.option_score", "option score must be within -15..15")
			}

			hasNonNegative = hasNonNegative || o.Score >= 0
		}

		if !hasNonNegative {
			return invalid("criterion.option_score", "at least one option score must be 0 or more")
		}
	case CriterionTypeYes:
	default:
		return invalid("criterion.type", fmt.Sprintf("unknown criterion type %d", c.Type))
	}

	return nil
}

func invalid(reason, msg string) error {
	return errors.InvalidArgument(msg, errors.WithID("audit.scorecard."+reason))
}

// structure is the part of a form StructureEqual compares, in display order: the tree of Scorecard.Items without
// the descriptive texts (group names, criterion descriptions).
type structure struct {
	Items []structureItem `json:"items"`
}

// structureItem holds exactly one of criterion and group.
type structureItem struct {
	Criterion *structureCriterion `json:"criterion,omitempty"`
	Group     *structureGroup     `json:"group,omitempty"`
}

type structureGroup struct {
	ID       uuid.UUID            `json:"id"`
	Criteria []structureCriterion `json:"criteria"`
}

type structureCriterion struct {
	ID               uuid.UUID     `json:"id"`
	Type             CriterionType `json:"type"`
	Text             string        `json:"text"`
	Required         bool          `json:"required"`
	Critical         bool          `json:"critical"`
	AllowNA          bool          `json:"allow_na"`
	Min              int16         `json:"min"`
	Max              int16         `json:"max"`
	Weight           float64       `json:"weight"`
	CommentRequired  bool          `json:"comment_required"`
	CommentThreshold *int16        `json:"comment_threshold"`
	Options          []Option      `json:"options"`
}

// StructureEqual reports whether next keeps the structure of s (Confluence «Е2. Scorecards», AC_02.12.02: a form
// with evaluations can change only its descriptive fields).
func (s *Scorecard) StructureEqual(next *Scorecard) bool {
	if !slices.Equal(slices.Sorted(slices.Values(s.Types)), slices.Sorted(slices.Values(next.Types))) {
		return false
	}

	return string(s.structure()) == string(next.structure())
}

// structure is the canonical JSON of the form structure.
func (s *Scorecard) structure() []byte {
	out := structure{Items: make([]structureItem, 0, len(s.Items))}

	for _, it := range s.Items {
		var si structureItem

		if it.Criterion != nil {
			sc := it.Criterion.structure()
			si.Criterion = &sc
		}

		if g := it.Group; g != nil {
			sg := structureGroup{ID: g.ID, Criteria: make([]structureCriterion, 0, len(g.Criteria))}

			for i := range g.Criteria {
				sg.Criteria = append(sg.Criteria, g.Criteria[i].structure())
			}

			si.Group = &sg
		}

		out.Items = append(out.Items, si)
	}

	// Marshal cannot fail: the structs hold only strings, numbers, bools and uuids.
	b, _ := json.Marshal(out)

	return b
}

func (c *Criterion) structure() structureCriterion {
	return structureCriterion{
		ID: c.ID, Type: c.Type, Text: c.Text,
		Required: c.Required, Critical: c.Critical, AllowNA: c.AllowNA,
		Min: c.Min, Max: c.Max, Weight: c.Weight,
		CommentRequired: c.CommentRequired, CommentThreshold: c.CommentThreshold,
		// Never nil: no options and an empty list are the same structure.
		Options: append(make([]Option, 0, len(c.Options)), c.Options...),
	}
}

// Lookup is a reference to another entity, carrying just enough to display it.
type Lookup struct {
	ID   int64
	Name string
}

// ScorecardView is a scorecard with the names the API shows next to its ids.
type ScorecardView struct {
	Scorecard

	Creator *Lookup
	Updater *Lookup
	Teams   []Lookup
}

// ScorecardSearch selects a page of scorecards; zero values disable a filter.
type ScorecardSearch struct {
	Page int
	Size int
	// Sort is "+field,-field"; empty sorts by -created_at.
	Sort string
	// Fields picks the parts to load; scalar columns always come back, "teams" and "items" are loaded only
	// when listed. Empty loads everything except items.
	Fields []string
	// Q matches the form name or the text of any of its criteria; `*` is any characters.
	Q        string
	IDs      []int64
	TeamIDs  []int64
	Enabled  *bool
	Editable *bool
	Types    []InteractionType
	// UserID: only forms without teams or with a team this user is an agent of (cc_agent.user_id); 0 = no filter.
	UserID int64
}
