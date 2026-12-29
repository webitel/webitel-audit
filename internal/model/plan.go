package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

const (
	MaxPlanVolume = 100
	// MaxConditionValueSize limits the value of one condition, in bytes of compact JSON.
	MaxConditionValueSize = 2 << 10
)

// ErrPlanScorecardUnknown is returned for a scorecard id that names no scorecard of the domain.
var ErrPlanScorecardUnknown = errors.InvalidArgument("scorecard is unknown in this domain",
	errors.WithID("audit.plan.scorecard_unknown"))

// Fields of a plan update mask.
const (
	PlanMaskName                = "name"
	PlanMaskDescription         = "description"
	PlanMaskTypes               = "types"
	PlanMaskPriority            = "priority"
	PlanMaskConditions          = "conditions"
	PlanMaskVolumePercent       = "volume_percent"
	PlanMaskDueInSec            = "due_in_sec"
	PlanMaskScorecard           = "scorecard"
	PlanMaskAllowOtherScorecard = "allow_other_scorecard"
	PlanMaskTranscribe          = "transcribe"
	PlanMaskEvaluators          = "evaluators"
)

var PlanMaskAll = []string{
	PlanMaskName, PlanMaskDescription, PlanMaskTypes, PlanMaskPriority, PlanMaskConditions,
	PlanMaskVolumePercent, PlanMaskDueInSec, PlanMaskScorecard, PlanMaskAllowOtherScorecard, PlanMaskTranscribe, PlanMaskEvaluators,
}

type Plan struct {
	ID          int64
	DomainID    int64
	Name        string
	Description string
	Types       []InteractionType
	Priority    int32
	Enabled     bool
	// EnabledAt is the last switch to On; nil while the plan has never been On.
	EnabledAt  *time.Time
	Conditions []Condition
	// VolumePercent is the percent of matching interactions to assign; MaxPlanVolume means all.
	VolumePercent int16
	// DueIn is the time to evaluate an assigned interaction; nil means no due date.
	DueIn               *time.Duration
	ScorecardID         int32
	AllowOtherScorecard bool
	Transcribe          bool
	EvaluatorUserIDs    []int64
	EvaluatorTeamIDs    []int64
	CreatedAt           time.Time
	CreatedBy           int64
	UpdatedAt           time.Time
	UpdatedBy           int64
}

// Condition is one interaction filter row of a plan.
type Condition struct {
	Column string          `json:"column"`
	Value  json.RawMessage `json:"value"`
}

// PlanView is a plan with the names the API shows next to its ids.
type PlanView struct {
	Plan

	Scorecard      *Lookup
	EvaluatorUsers []Lookup
	EvaluatorTeams []Lookup
	Creator        *Lookup
	Updater        *Lookup

	PendingCount   int32
	OverdueCount   int32
	CompletedCount int32
	SkippedCount   int32
}

// PlanSearch selects a page of plans; zero values disable a filter.
type PlanSearch struct {
	Page int
	Size int
	// Sort is "+field,-field"; empty sorts by -created_at.
	Sort string
	// Fields picks the parts to load; scalar columns and the scorecard always come back, "evaluators" and
	// "conditions" only when listed. Empty loads everything except conditions.
	Fields []string
	// Q matches the plan name; `*` is any characters.
	Q            string
	IDs          []int64
	Types        []InteractionType
	ScorecardIDs []int64
	Enabled      *bool
}

func (p *Plan) Clone() Plan {
	out := *p
	out.Types = slices.Clone(p.Types)
	out.EvaluatorUserIDs = slices.Clone(p.EvaluatorUserIDs)
	out.EvaluatorTeamIDs = slices.Clone(p.EvaluatorTeamIDs)
	out.Conditions = slices.Clone(p.Conditions)

	for i := range out.Conditions {
		out.Conditions[i].Value = slices.Clone(p.Conditions[i].Value)
	}

	if p.EnabledAt != nil {
		v := *p.EnabledAt
		out.EnabledAt = &v
	}

	if p.DueIn != nil {
		v := *p.DueIn
		out.DueIn = &v
	}

	return out
}

// Merge copies the mask fields of in to p; unknown names are skipped. Enabled is skipped as not updatebale.
func (p *Plan) Merge(in *Plan, mask []string) {
	for _, name := range mask {
		switch name {
		case PlanMaskName:
			p.Name = in.Name
		case PlanMaskDescription:
			p.Description = in.Description
		case PlanMaskTypes:
			p.Types = in.Types
		case PlanMaskPriority:
			p.Priority = in.Priority
		case PlanMaskConditions:
			p.Conditions = in.Conditions
		case PlanMaskVolumePercent:
			p.VolumePercent = in.VolumePercent
		case PlanMaskDueInSec:
			p.DueIn = in.DueIn
		case PlanMaskScorecard:
			p.ScorecardID = in.ScorecardID
		case PlanMaskAllowOtherScorecard:
			p.AllowOtherScorecard = in.AllowOtherScorecard
		case PlanMaskTranscribe:
			p.Transcribe = in.Transcribe
		case PlanMaskEvaluators:
			p.EvaluatorUserIDs = in.EvaluatorUserIDs
			p.EvaluatorTeamIDs = in.EvaluatorTeamIDs
		}
	}
}

// Validate checks a plan and returns an InvalidArgument error with id audit.plan.<reason> for the
// first broken rule. Name uniqueness and the scorecard types (CheckScorecardTypes) need the database; a stored plan
// may lose its evaluators, so CheckEvaluators is separate.
func (p *Plan) Validate() error {
	if p.Name == "" {
		return invalidPlan("name_required", "name is required")
	}

	if n := utf8.RuneCountInString(p.Name); n < 3 || n > 256 {
		return invalidPlan("name_length", "name must be 3 to 256 characters")
	}

	if utf8.RuneCountInString(p.Description) > 516 {
		return invalidPlan("description_length", "description must be at most 516 characters")
	}

	if len(p.Types) == 0 {
		return invalidPlan("types_required", "at least one interaction type is required")
	}

	for _, t := range p.Types {
		if t < InteractionTypeCall || t > InteractionTypeEmail {
			return invalidPlan("types_unknown", fmt.Sprintf("unknown interaction type %d", t))
		}
	}

	if p.Priority < 0 {
		return invalidPlan("priority_negative", "priority must be 0 or more")
	}

	if len(p.Conditions) == 0 {
		return invalidPlan("conditions_required", "at least one condition is required")
	}

	for i := range p.Conditions {
		if err := p.Conditions[i].validate(); err != nil {
			return errors.InvalidArgument(fmt.Sprintf("condition %d: %s", i+1, err), errors.WithID(errors.ID(err)))
		}
	}

	if slices.ContainsFunc(p.EvaluatorUserIDs, nonPositive) || slices.ContainsFunc(p.EvaluatorTeamIDs, nonPositive) {
		return invalidPlan("evaluator_id_invalid", "evaluator ids must be positive")
	}

	if p.VolumePercent == 0 {
		return invalidPlan("volume_percent_required", "volume_percent is required")
	}

	if p.VolumePercent < 0 || p.VolumePercent > MaxPlanVolume {
		return invalidPlan("volume_percent_range", fmt.Sprintf("volume_percent must be 1 to %d", MaxPlanVolume))
	}

	if p.DueIn != nil && (*p.DueIn <= 0 || *p.DueIn%time.Hour != 0) {
		return invalidPlan("due_in_whole_hours", "due_in_sec must be a whole number of hours")
	}

	if p.ScorecardID <= 0 {
		return invalidPlan("scorecard_required", "scorecard.id is required")
	}

	return nil
}

// CheckEvaluators returns an InvalidArgument error when the plan has no evaluator user and no team.
func (p *Plan) CheckEvaluators() error {
	if len(p.EvaluatorUserIDs) == 0 && len(p.EvaluatorTeamIDs) == 0 {
		return invalidPlan("evaluators_required", "at least one evaluator user or team is required")
	}

	return nil
}

// validate returns the first broken rule; Plan.Validate adds the position of the condition.
func (c *Condition) validate() error {
	if c.Column == "" {
		return invalidPlan("condition_column_required", "column is required")
	}

	// Postgres adds spaces to stored JSON, so the size is taken without them.
	var compact bytes.Buffer
	if err := json.Compact(&compact, c.Value); err != nil {
		return invalidPlan("condition_value_invalid", "value must be valid JSON")
	}

	if compact.Len() > MaxConditionValueSize {
		return invalidPlan("condition_value_too_large", fmt.Sprintf("value must be at most %d bytes", MaxConditionValueSize))
	}

	return nil
}

// RequiresScorecardCheck reports whether the change from before needs an enabled scorecard that supports the plan types:
// the plan is enabled and the change touches its scorecard or types. A disabled plan is checked when it is enabled.
func (p *Plan) RequiresScorecardCheck(before *Plan) bool {
	if p == nil || before == nil {
		return false
	}
	return before.Enabled && (p.ScorecardID != before.ScorecardID || !slices.Equal(p.Types, before.Types))
}

// CheckScorecardTypes reports whether a scorecard with types supports every interaction type of the plan.
func (p *Plan) CheckScorecardTypes(types []InteractionType) error {
	for _, t := range p.Types {
		if !slices.Contains(types, t) {
			return invalidPlan("scorecard_types_unsupported", fmt.Sprintf("scorecard does not support interaction type %d", t))
		}
	}

	return nil
}

func nonPositive(id int64) bool {
	return id <= 0
}

func invalidPlan(reason, msg string) error {
	return errors.InvalidArgument(msg, errors.WithID("audit.plan."+reason))
}
