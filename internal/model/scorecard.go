package model

import (
	"crypto/sha256"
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
	ScorecardMaskName        = "name"
	ScorecardMaskDescription = "description"
	ScorecardMaskEnabled     = "enabled"
	ScorecardMaskTypes       = "types"
	ScorecardMaskTeams       = "teams"
	ScorecardMaskItems       = "items"
)

// ScorecardMaskAll lists every field an update can change.
var ScorecardMaskAll = []string{
	ScorecardMaskName, ScorecardMaskDescription, ScorecardMaskEnabled, ScorecardMaskTypes, ScorecardMaskTeams, ScorecardMaskItems,
}

var ErrNotEditable = errors.New("scorecard has evaluations, its structure cannot be changed",
	errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.scorecard.not_editable"))

type Scorecard struct {
	ID          int32
	DomainID    int64
	Name        string
	Description string
	Enabled     bool
	// Editable is false once the form has evaluations.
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
	// slices.Clone keeps nil as nil, so a clone is reflect.DeepEqual to the original.
	out.Items = slices.Clone(s.Items)

	for i, it := range s.Items {
		if it.Criterion != nil {
			c := it.Criterion.clone()
			out.Items[i].Criterion = &c
		}

		if it.Group == nil {
			continue
		}

		g := *it.Group
		g.Criteria = slices.Clone(it.Group.Criteria)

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
		case ScorecardMaskName:
			s.Name = in.Name
		case ScorecardMaskDescription:
			s.Description = in.Description
		case ScorecardMaskEnabled:
			s.Enabled = in.Enabled
		case ScorecardMaskTypes:
			s.Types = in.Types
		case ScorecardMaskTeams:
			s.TeamIDs = in.TeamIDs
		case ScorecardMaskItems:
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

// Normalize trims names, issues missing ids and makes a Yes criterion weight 1 and not required.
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

	// An enabled form needs a required Score/Choice criterion with max > 0.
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

	if c.Weight < WeightMin || c.Weight > WeightMax || math.Abs(c.Weight*100-math.Round(c.Weight*100)) > 1e-9 {
		return invalid("criterion.weight", "weight must be 1 to 10 with at most two decimals")
	}

	switch c.Type {
	case CriterionTypeScore:
		if c.Min < ScoreMin || c.Max > ScoreMax || c.Min > c.Max || c.Max < 0 {
			return invalid("criterion.score_range", "score range must satisfy -15 <= min <= max <= 15 and max >= 0")
		}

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
		if c.Critical && !c.CommentRequired {
			return invalid("criterion.comment_required", "comment_required must be set for a critical criterion")
		}
	default:
		return invalid("criterion.type", fmt.Sprintf("unknown criterion type %d", c.Type))
	}

	return nil
}

func invalid(reason, msg string) error {
	return errors.InvalidArgument(msg, errors.WithID("audit.scorecard."+reason))
}

// snapshot is the canonical JSON of the form items, in display order, in the shape of Scorecard.items in the API: a
// criterion carries exactly one of score, choice and yes. It is stored as the content of a rating snapshot;
// StructureEqual compares it without the descriptive texts (group names, criterion descriptions).
type snapshot struct {
	Items []snapshotItem `json:"items"`
}

type snapshotItem struct {
	Criterion *snapshotCriterion `json:"criterion,omitempty"`
	Group     *snapshotGroup     `json:"group,omitempty"`
}

type snapshotGroup struct {
	ID       uuid.UUID           `json:"id"`
	Name     string              `json:"name"`
	Criteria []snapshotCriterion `json:"criteria"`
}

type snapshotCriterion struct {
	ID          uuid.UUID       `json:"id"`
	Text        string          `json:"text"`
	Description string          `json:"description"`
	AllowNA     bool            `json:"allow_na"`
	Score       *snapshotScore  `json:"score,omitempty"`
	Choice      *snapshotChoice `json:"choice,omitempty"`
	Yes         *snapshotYes    `json:"yes,omitempty"`
}

type snapshotScore struct {
	Scale snapshotScale `json:"scale"`
	// A threshold makes the comment required, as in the API.
	CommentThreshold *int16  `json:"comment_threshold,omitempty"`
	Required         bool    `json:"required"`
	Weight           float64 `json:"weight"`
}

type snapshotScale struct {
	First int16 `json:"first"`
	Last  int16 `json:"last"`
}

type snapshotChoice struct {
	Options  []snapshotOption `json:"options"`
	Required bool             `json:"required"`
	Weight   float64          `json:"weight"`
}

type snapshotOption struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	Score           float32   `json:"score"`
	CommentRequired bool      `json:"comment_required"`
}

type snapshotYes struct {
	Critical        bool `json:"critical"`
	CommentRequired bool `json:"comment_required"`
}

// StructureEqual reports whether next keeps the structure of s: a form with evaluations can change only its
// descriptive fields.
func (s *Scorecard) StructureEqual(next *Scorecard) bool {
	if !slices.Equal(slices.Sorted(slices.Values(s.Types)), slices.Sorted(slices.Values(next.Types))) {
		return false
	}

	return string(s.content(false)) == string(next.content(false))
}

func (s *Scorecard) SnapshotContent() []byte {
	return s.content(true)
}

// ContentHash is the sha256 of SnapshotContent: one snapshot is stored per distinct content of a scorecard.
func (s *Scorecard) ContentHash() []byte {
	sum := sha256.Sum256(s.SnapshotContent())

	return sum[:]
}

// content is the canonical JSON of the items; full adds the descriptive texts that StructureEqual ignores.
func (s *Scorecard) content(full bool) []byte {
	out := snapshot{Items: make([]snapshotItem, 0, len(s.Items))}

	for _, it := range s.Items {
		var si snapshotItem

		if it.Criterion != nil {
			sc := it.Criterion.snapshot(full)
			si.Criterion = &sc
		}

		if g := it.Group; g != nil {
			sg := snapshotGroup{ID: g.ID, Criteria: make([]snapshotCriterion, 0, len(g.Criteria))}
			if full {
				sg.Name = g.Name
			}

			for i := range g.Criteria {
				sg.Criteria = append(sg.Criteria, g.Criteria[i].snapshot(full))
			}

			si.Group = &sg
		}

		out.Items = append(out.Items, si)
	}

	// Marshal cannot fail: the structs hold only strings, numbers, bools and uuids.
	b, _ := json.Marshal(out)

	return b
}

func (c *Criterion) snapshot(full bool) snapshotCriterion {
	out := snapshotCriterion{ID: c.ID, Text: c.Text, AllowNA: c.AllowNA}
	if full {
		out.Description = c.Description
	}

	switch c.Type {
	case CriterionTypeScore:
		out.Score = &snapshotScore{
			Scale: snapshotScale{First: c.Min, Last: c.Max}, CommentThreshold: c.CommentThreshold,
			Required: c.Required, Weight: c.Weight,
		}
	case CriterionTypeChoice:
		// Never nil: no options and an empty list are the same structure.
		out.Choice = &snapshotChoice{Options: make([]snapshotOption, 0, len(c.Options)), Required: c.Required, Weight: c.Weight}
		for _, o := range c.Options {
			out.Choice.Options = append(out.Choice.Options, snapshotOption(o))
		}
	case CriterionTypeYes:
		out.Yes = &snapshotYes{Critical: c.Critical, CommentRequired: c.CommentRequired}
	}

	return out
}

// ScorecardFromSnapshot restores the items of a form from SnapshotContent; the form header stays empty.
func ScorecardFromSnapshot(content []byte) (*Scorecard, error) {
	var in snapshot
	if err := json.Unmarshal(content, &in); err != nil {
		return nil, errors.Internal("invalid scorecard snapshot", errors.WithCause(err))
	}

	out := &Scorecard{Items: make([]Item, 0, len(in.Items))}

	for _, it := range in.Items {
		var item Item

		if it.Criterion != nil {
			c := it.Criterion.criterion()
			item.Criterion = &c
		}

		if g := it.Group; g != nil {
			item.Group = &Group{ID: g.ID, Name: g.Name, Criteria: make([]Criterion, 0, len(g.Criteria))}

			for i := range g.Criteria {
				item.Group.Criteria = append(item.Group.Criteria, g.Criteria[i].criterion())
			}
		}

		out.Items = append(out.Items, item)
	}

	return out, nil
}

func (c *snapshotCriterion) criterion() Criterion {
	out := Criterion{ID: c.ID, Text: c.Text, Description: c.Description, AllowNA: c.AllowNA}

	switch {
	case c.Score != nil:
		out.Type = CriterionTypeScore
		out.Min, out.Max = c.Score.Scale.First, c.Score.Scale.Last
		out.Required, out.Weight = c.Score.Required, c.Score.Weight
		out.CommentRequired, out.CommentThreshold = c.Score.CommentThreshold != nil, c.Score.CommentThreshold
	case c.Choice != nil:
		out.Type = CriterionTypeChoice
		out.Required, out.Weight = c.Choice.Required, c.Choice.Weight

		for _, o := range c.Choice.Options {
			out.Options = append(out.Options, Option(o))
		}
	case c.Yes != nil:
		// Yes is never required and counts with weight 1, as Normalize sets it.
		out.Type = CriterionTypeYes
		out.Weight = 1
		out.Critical, out.CommentRequired = c.Yes.Critical, c.Yes.CommentRequired
	}

	return out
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
