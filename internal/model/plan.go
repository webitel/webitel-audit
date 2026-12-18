package model

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

type DueUnit int16

const (
	DueUnitHour DueUnit = 1
	DueUnitDay  DueUnit = 2
)

const MaxPlanVolume = 100

// Fields of a plan update mask.
const (
	PlanMaskName                = "name"
	PlanMaskDescription         = "description"
	PlanMaskEnabled             = "enabled"
	PlanMaskTypes               = "types"
	PlanMaskPriority            = "priority"
	PlanMaskConditions          = "conditions"
	PlanMaskVolume              = "volume"
	PlanMaskDueIn               = "due_in"
	PlanMaskScorecard           = "scorecard"
	PlanMaskAllowOtherScorecard = "allow_other_scorecard"
	PlanMaskTranscribe          = "transcribe"
	PlanMaskEvaluators          = "evaluators"
)

var PlanMaskAll = []string{
	PlanMaskName, PlanMaskDescription, PlanMaskEnabled, PlanMaskTypes, PlanMaskPriority, PlanMaskConditions,
	PlanMaskVolume, PlanMaskDueIn, PlanMaskScorecard, PlanMaskAllowOtherScorecard, PlanMaskTranscribe, PlanMaskEvaluators,
}

type Plan struct {
	ID          int32
	DomainID    int64
	Name        string
	Description string
	Types       []InteractionType
	Priority    int32
	Enabled     bool
	// EnabledAt is the last switch to On; nil while the plan has never been On.
	EnabledAt  *time.Time
	Conditions []Condition
	// Volume is the percent of matching interactions to assign; MaxPlanVolume means all.
	Volume int16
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
// WIP, not final shape: columns and value shapes will follow the Interactions filters (E3) and the plan engine.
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

func (u DueUnit) duration() time.Duration {
	switch u {
	case DueUnitHour:
		return time.Hour
	case DueUnitDay:
		return 24 * time.Hour
	default:
		return 0
	}
}

// SetDueIn sets DueIn to n units.
func (p *Plan) SetDueIn(n int64, unit DueUnit) error {
	d := unit.duration()
	if d == 0 {
		return invalidPlan("due_in.unit", fmt.Sprintf("unknown due unit %d", unit))
	}

	if n <= 0 || n > math.MaxInt64/int64(d) {
		return invalidPlan("due_in", "due in must be a positive number of units")
	}

	v := time.Duration(n) * d
	p.DueIn = &v

	return nil
}

// GetDueIn returns DueIn in days when it is a whole number of days, otherwise in hours; ok is false without a due date.
func (p *Plan) GetDueIn() (n int64, unit DueUnit, ok bool) {
	if p.DueIn == nil {
		return 0, 0, false
	}

	unit = DueUnitHour
	if *p.DueIn%DueUnitDay.duration() == 0 {
		unit = DueUnitDay
	}

	return int64(*p.DueIn / unit.duration()), unit, true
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

// Merge copies the mask fields of in to p; unknown names are skipped. EnabledAt is set by the store.
func (p *Plan) Merge(in *Plan, mask []string) {
	for _, name := range mask {
		switch name {
		case PlanMaskName:
			p.Name = in.Name
		case PlanMaskDescription:
			p.Description = in.Description
		case PlanMaskEnabled:
			p.Enabled = in.Enabled
		case PlanMaskTypes:
			p.Types = in.Types
		case PlanMaskPriority:
			p.Priority = in.Priority
		case PlanMaskConditions:
			p.Conditions = in.Conditions
		case PlanMaskVolume:
			p.Volume = in.Volume
		case PlanMaskDueIn:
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

// Normalize trims texts, sorts the types and sorts and deduplicates the evaluators.
func (p *Plan) Normalize() {
	p.Name = strings.TrimSpace(p.Name)

	slices.Sort(p.Types)

	slices.Sort(p.EvaluatorUserIDs)
	p.EvaluatorUserIDs = slices.Compact(p.EvaluatorUserIDs)

	slices.Sort(p.EvaluatorTeamIDs)
	p.EvaluatorTeamIDs = slices.Compact(p.EvaluatorTeamIDs)

	for i := range p.Conditions {
		p.Conditions[i].Column = strings.TrimSpace(p.Conditions[i].Column)
	}
}

// Validate checks a normalized plan and returns an InvalidArgument error with id audit.plan.<reason> for the
// first broken rule. Name uniqueness and the scorecard types (CheckScorecardTypes) need the database.
func (p *Plan) Validate() error {
	if n := utf8.RuneCountInString(p.Name); n < 3 || n > 256 {
		return invalidPlan("name", "name must be 3 to 256 characters")
	}

	if utf8.RuneCountInString(p.Description) > 516 {
		return invalidPlan("description", "description must be at most 516 characters")
	}

	if len(p.Types) == 0 {
		return invalidPlan("types", "at least one interaction type is required")
	}

	for i, t := range p.Types {
		if t < InteractionTypeCall || t > InteractionTypeEmail {
			return invalidPlan("types", fmt.Sprintf("unknown interaction type %d", t))
		}

		if i > 0 && p.Types[i-1] == t {
			return invalidPlan("types", fmt.Sprintf("duplicate interaction type %d", t))
		}
	}

	if p.Priority < 0 {
		return invalidPlan("priority", "priority must be 0 or more")
	}

	if len(p.Conditions) == 0 {
		return invalidPlan("conditions", "at least one condition is required")
	}

	for i, c := range p.Conditions {
		if c.Column == "" {
			return invalidPlan("condition.column", fmt.Sprintf("condition %d: column is required", i+1))
		}

		if !json.Valid(c.Value) {
			return invalidPlan("condition.value", fmt.Sprintf("condition %d: value must be valid JSON", i+1))
		}
	}

	if len(p.EvaluatorUserIDs) == 0 && len(p.EvaluatorTeamIDs) == 0 {
		return invalidPlan("evaluators", "at least one evaluator user or team is required")
	}

	if slices.ContainsFunc(p.EvaluatorUserIDs, nonPositive) || slices.ContainsFunc(p.EvaluatorTeamIDs, nonPositive) {
		return invalidPlan("evaluators", "evaluator ids must be positive")
	}

	if p.Volume < 1 || p.Volume > MaxPlanVolume {
		return invalidPlan("volume", fmt.Sprintf("volume must be 1 to %d percent", MaxPlanVolume))
	}

	if p.DueIn != nil && (*p.DueIn <= 0 || *p.DueIn%time.Hour != 0) {
		return invalidPlan("due_in", "due in must be a positive whole number of hours")
	}

	if p.ScorecardID <= 0 {
		return invalidPlan("scorecard", "scorecard is required")
	}

	return nil
}

// CheckScorecardTypes reports whether a scorecard with types supports every interaction type of the plan.
func (p *Plan) CheckScorecardTypes(types []InteractionType) error {
	for _, t := range p.Types {
		if !slices.Contains(types, t) {
			return invalidPlan("scorecard.types", fmt.Sprintf("scorecard does not support interaction type %d", t))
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
