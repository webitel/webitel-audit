package model

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

func ptr[T any](v T) *T { return &v }

// validScorecard is an enabled form that passes Validate after Normalize: a group with a Score criterion, then a
// loose Option and a loose Yes criterion.
func validScorecard() *Scorecard {
	return &Scorecard{
		Name:    "Call quality",
		Enabled: true,
		Types:   []InteractionType{InteractionTypeCall},
		TeamIDs: []int64{1},
		Items: []Item{
			{Group: &Group{Name: "Greeting", Criteria: []Criterion{
				{Type: CriterionTypeScore, Text: "Greeted the customer", Required: true, Min: -2, Max: 5, Weight: 1},
			}}},
			{Criterion: &Criterion{Type: CriterionTypeChoice, Text: "Tone", Weight: 1, Options: []Option{{Name: "Bad", Score: -1}, {Name: "Good", Score: 2.5}}}},
			{Criterion: &Criterion{Type: CriterionTypeYes, Text: "Rude words", Critical: true, CommentRequired: true}},
		},
	}
}

// crit is the i-th criterion of s in display order.
func crit(s *Scorecard, i int) *Criterion { return s.Criteria()[i] }

func group(s *Scorecard) *Group { return s.Items[0].Group }

func TestScorecardNormalize(t *testing.T) {
	s := validScorecard()
	s.Name = "  Call quality  "
	group(s).Name = " Greeting "
	crit(s, 2).Required = true
	s.Normalize()

	assert.Equal(t, "Call quality", s.Name)
	assert.Equal(t, "Greeting", group(s).Name)
	assert.NotEqual(t, uuid.Nil, group(s).ID)

	for _, c := range s.Criteria() {
		assert.NotEqual(t, uuid.Nil, c.ID)
	}

	assert.NotEqual(t, uuid.Nil, crit(s, 1).Options[0].ID)
	assert.False(t, crit(s, 2).Required)
	assert.True(t, crit(s, 2).CommentRequired)
	assert.InDelta(t, 1.0, crit(s, 2).Weight, 0, `Say "Yes" weight is 1`)
}

func TestScorecardNormalizeKeepsZeroWeight(t *testing.T) {
	s := validScorecard()
	crit(s, 0).Weight = 0
	s.Normalize()

	// Weight 0 is not read as 1: weight is required 1..10.
	assert.Zero(t, crit(s, 0).Weight)
	require.Error(t, s.Validate())
}

func TestScorecardCriteriaInDisplayOrder(t *testing.T) {
	s := &Scorecard{Items: []Item{
		{Criterion: &Criterion{Text: "a"}},
		{Group: &Group{Criteria: []Criterion{{Text: "b"}, {Text: "c"}}}},
		{Criterion: &Criterion{Text: "d"}},
		{Group: &Group{}},
	}}

	got := make([]string, 0, len(s.Criteria()))
	for _, c := range s.Criteria() {
		got = append(got, c.Text)
	}

	assert.Equal(t, []string{"a", "b", "c", "d"}, got)
}

func TestScorecardCloneIsDeep(t *testing.T) {
	s := validScorecard()
	crit(s, 0).CommentRequired, crit(s, 0).CommentThreshold = true, ptr[int16](1)
	c := s.Clone()

	group(&c).Name = "x"
	crit(&c, 0).Text = "x"
	*crit(&c, 0).CommentThreshold = 3
	crit(&c, 1).Options[0].Name = "x"
	crit(&c, 2).Text = "x"

	assert.Equal(t, "Greeting", group(s).Name)
	assert.Equal(t, "Greeted the customer", crit(s, 0).Text)
	assert.Equal(t, int16(1), *crit(s, 0).CommentThreshold)
	assert.Equal(t, "Bad", crit(s, 1).Options[0].Name)
	assert.Equal(t, "Rude words", crit(s, 2).Text)
}

// The store compares a clone with the mutated form to skip unchanged items, so nil must stay nil.
func TestScorecardCloneKeepsNil(t *testing.T) {
	s := validScorecard()
	s.Items = append(s.Items, Item{Group: &Group{Name: "Empty"}})
	assert.True(t, reflect.DeepEqual(*s, s.Clone()))

	empty := &Scorecard{Name: "No items"}
	assert.True(t, reflect.DeepEqual(*empty, empty.Clone()))
}

func TestScorecardNormalizeYesWeight(t *testing.T) {
	s := validScorecard()
	crit(s, 1).Weight = 3
	crit(s, 2).Weight = 5
	s.Normalize()

	assert.InDelta(t, 3.0, crit(s, 1).Weight, 0, "Option keeps its weight")
	assert.InDelta(t, 1.0, crit(s, 2).Weight, 0, `Say "Yes" weight is reset to 1`)
}

func TestScorecardNormalizeKeepsCriticalWithoutComment(t *testing.T) {
	s := validScorecard()
	crit(s, 2).CommentRequired = false
	s.Normalize()

	assert.False(t, crit(s, 2).CommentRequired, "not forced: Validate refuses it")
}

func TestScorecardValidate(t *testing.T) {
	tests := []struct {
		name   string
		modify func(s *Scorecard)
		wantID string // empty: valid
	}{
		{"valid", func(*Scorecard) {}, ""},
		// Name 3..256 characters, description up to 516, as in the engine.
		{"name too short", func(s *Scorecard) { s.Name = "ab" }, "audit.scorecard.name"},
		{"name counted in characters", func(s *Scorecard) { s.Name = strings.Repeat("ї", 256) }, ""},
		{"name too long", func(s *Scorecard) { s.Name = strings.Repeat("a", 257) }, "audit.scorecard.name"},
		{"description too long", func(s *Scorecard) { s.Description = strings.Repeat("a", 517) }, "audit.scorecard.description"},
		{"no interaction type", func(s *Scorecard) { s.Types = nil }, "audit.scorecard.types"},
		{"unknown interaction type", func(s *Scorecard) { s.Types = []InteractionType{4} }, "audit.scorecard.types"},
		{"duplicate interaction type", func(s *Scorecard) {
			s.Types = []InteractionType{InteractionTypeChat, InteractionTypeChat}
		}, "audit.scorecard.types"},
		{"unknown criterion type", func(s *Scorecard) { crit(s, 0).Type = 4 }, "audit.scorecard.criterion.type"},
		{"empty text", func(s *Scorecard) { crit(s, 0).Text = "  " }, "audit.scorecard.criterion.text"},
		{"score min below -15", func(s *Scorecard) { crit(s, 0).Min = -16 }, "audit.scorecard.criterion.score_range"},
		{"score max above 15", func(s *Scorecard) { crit(s, 0).Max = 16 }, "audit.scorecard.criterion.score_range"},
		{"score min above max", func(s *Scorecard) { crit(s, 0).Min = 6 }, "audit.scorecard.criterion.score_range"},
		{"score min equals max", func(s *Scorecard) { crit(s, 0).Min = 5 }, ""},
		{"score max negative", func(s *Scorecard) { crit(s, 0).Min, crit(s, 0).Max = -5, -1 }, "audit.scorecard.criterion.score_range"},
		{"option without options", func(s *Scorecard) { crit(s, 1).Options = nil }, "audit.scorecard.criterion.options"},
		{"option score out of range", func(s *Scorecard) { crit(s, 1).Options[0].Score = -15.5 }, "audit.scorecard.criterion.option_score"},
		{"option scores all negative", func(s *Scorecard) { crit(s, 1).Options[1].Score = -0.5 }, "audit.scorecard.criterion.option_score"},
		{"weight NaN", func(s *Scorecard) { crit(s, 0).Weight = math.NaN() }, "audit.scorecard.criterion.weight"},
		{"weight +Inf", func(s *Scorecard) { crit(s, 0).Weight = math.Inf(1) }, "audit.scorecard.criterion.weight"},
		{"weight -Inf", func(s *Scorecard) { crit(s, 0).Weight = math.Inf(-1) }, "audit.scorecard.criterion.weight"},
		{"weight below 1", func(s *Scorecard) { crit(s, 0).Weight = 0.5 }, "audit.scorecard.criterion.weight"},
		{"weight above 10", func(s *Scorecard) { crit(s, 0).Weight = 10.01 }, "audit.scorecard.criterion.weight"},
		{"weight three decimals", func(s *Scorecard) { crit(s, 0).Weight = 1.125 }, "audit.scorecard.criterion.weight"},
		{"weight two decimals", func(s *Scorecard) { crit(s, 0).Weight = 9.99 }, ""},
		{"comment threshold missing", func(s *Scorecard) { crit(s, 0).CommentRequired = true }, "audit.scorecard.criterion.comment_threshold"},
		{"comment threshold outside scale", func(s *Scorecard) {
			crit(s, 0).CommentRequired, crit(s, 0).CommentThreshold = true, ptr[int16](6)
		}, "audit.scorecard.criterion.comment_threshold"},
		{"comment threshold inside scale", func(s *Scorecard) {
			crit(s, 0).CommentRequired, crit(s, 0).CommentThreshold = true, ptr[int16](-2)
		}, ""},
		{"empty group name", func(s *Scorecard) { group(s).Name = "   " }, "audit.scorecard.group.name"},
		{"duplicate group name", func(s *Scorecard) {
			s.Items = append(s.Items, Item{Group: &Group{Name: "Greeting "}})
		}, "audit.scorecard.group.name_duplicate"},
		{"group names differ in case", func(s *Scorecard) {
			s.Items = append(s.Items, Item{Group: &Group{Name: "GREETING"}})
		}, ""},
		{"empty group", func(s *Scorecard) { s.Items = append(s.Items, Item{Group: &Group{Name: "Empty"}}) }, ""},
		{"empty item", func(s *Scorecard) { s.Items = append(s.Items, Item{}) }, "audit.scorecard.item"},
		{"item with both", func(s *Scorecard) { s.Items[1].Group = &Group{Name: "Both"} }, "audit.scorecard.item"},
		{"weight 0", func(s *Scorecard) { crit(s, 0).Weight = 0 }, "audit.scorecard.criterion.weight"},
		{"weight 1", func(s *Scorecard) { crit(s, 0).Weight = 1 }, ""},
		{"weight 10", func(s *Scorecard) { crit(s, 0).Weight = 10 }, ""},
		{"choice weight 0", func(s *Scorecard) { crit(s, 1).Weight = 0 }, "audit.scorecard.criterion.weight"},
		{"choice weight 10.01", func(s *Scorecard) { crit(s, 1).Weight = 10.01 }, "audit.scorecard.criterion.weight"},
		{"yes without weight", func(s *Scorecard) { crit(s, 2).Weight = 0 }, ""},
		{"critical yes without comment", func(s *Scorecard) {
			crit(s, 2).CommentRequired = false
		}, "audit.scorecard.criterion.comment_required"},
		{"yes comment without critical", func(s *Scorecard) { crit(s, 2).Critical = false }, ""},
		// Limits of the model, no spec rule: see MaxCriteria and the other constants.
		{"too many criteria", func(s *Scorecard) {
			// Grouped criteria count too.
			for range MaxCriteria {
				group(s).Criteria = append(group(s).Criteria, Criterion{Type: CriterionTypeYes, Text: "q"})
			}
		}, "audit.scorecard.too_many"},
		{"too many groups", func(s *Scorecard) {
			for i := range MaxGroups {
				s.Items = append(s.Items, Item{Group: &Group{Name: strings.Repeat("g", i+2)}})
			}
		}, "audit.scorecard.too_many"},
		{"too many options", func(s *Scorecard) {
			for range MaxOptions {
				crit(s, 1).Options = append(crit(s, 1).Options, Option{Name: "o", Score: 1})
			}
		}, "audit.scorecard.criterion.options"},
		{"text too long", func(s *Scorecard) { crit(s, 0).Text = strings.Repeat("q", MaxTextLen+1) }, "audit.scorecard.criterion.text"},
		{"text at the limit", func(s *Scorecard) { crit(s, 0).Text = strings.Repeat("ї", MaxTextLen) }, ""},
		{"criterion description too long", func(s *Scorecard) {
			crit(s, 0).Description = strings.Repeat("d", MaxCriterionDescrLen+1)
		}, "audit.scorecard.criterion.description"},
		{"empty option name", func(s *Scorecard) { crit(s, 1).Options[0].Name = " " }, "audit.scorecard.criterion.option_name"},
		{"option name too long", func(s *Scorecard) {
			crit(s, 1).Options[0].Name = strings.Repeat("o", MaxOptionNameLen+1)
		}, "audit.scorecard.criterion.option_name"},
		{"option name at the limit", func(s *Scorecard) { crit(s, 1).Options[0].Name = strings.Repeat("ї", MaxOptionNameLen) }, ""},
		{"option score NaN", func(s *Scorecard) { crit(s, 1).Options[0].Score = float32(math.NaN()) }, "audit.scorecard.criterion.option_score"},
		{"option score Inf", func(s *Scorecard) { crit(s, 1).Options[0].Score = float32(math.Inf(1)) }, "audit.scorecard.criterion.option_score"},
		{"duplicate id", func(s *Scorecard) { crit(s, 1).ID = crit(s, 0).ID }, "audit.scorecard.duplicate_id"},
		{"criterion id equal to a group id", func(s *Scorecard) { group(s).ID = crit(s, 0).ID }, "audit.scorecard.duplicate_id"},
		{"enabled without required scored criterion", func(s *Scorecard) { crit(s, 0).Required = false }, "audit.scorecard.no_required_criterion"},
		{"enabled with required zero-max criterion", func(s *Scorecard) { crit(s, 0).Min, crit(s, 0).Max = -3, 0 }, "audit.scorecard.no_required_criterion"},
		{"enabled with required choice criterion", func(s *Scorecard) {
			crit(s, 0).Required, crit(s, 1).Required = false, true
		}, ""},
		{"disabled empty form", func(s *Scorecard) { s.Enabled, s.Items = false, nil }, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validScorecard()
			crit(s, 0).ID = uuid.New() // fixed before Normalize so "duplicate id" can copy it
			tt.modify(s)
			s.Normalize()

			err := s.Validate()
			if tt.wantID == "" {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)

			id, _ := errors.Lookup(err, errors.ErrKeyID)
			assert.Equal(t, tt.wantID, id)

			code, _ := errors.Lookup(err, errors.ErrKeyCode)
			assert.Equal(t, codes.InvalidArgument, code)
		})
	}
}

func TestCriterionMaxScore(t *testing.T) {
	option := Criterion{Type: CriterionTypeChoice, Weight: 2, Options: []Option{{Score: -3}, {Score: 4}, {Score: 1}}}
	assert.InDelta(t, 8.0, option.MaxScore(), 1e-9)

	score := Criterion{Type: CriterionTypeScore, Weight: 1.5, Min: -1, Max: 10}
	assert.InDelta(t, 15.0, score.MaxScore(), 1e-9)

	yes := Criterion{Type: CriterionTypeYes, Weight: 3}
	assert.Zero(t, yes.MaxScore())
}

func TestScorecardStructureEqual(t *testing.T) {
	base := validScorecard()
	base.Types = []InteractionType{InteractionTypeCall, InteractionTypeChat}
	base.Normalize()

	clone := func() *Scorecard {
		next := base.Clone()

		return &next
	}

	next := clone()
	next.Name, next.Description, next.TeamIDs = "Renamed", "new", nil
	crit(next, 0).Description = "clarified"
	group(next).Name = "Opening"
	next.Types = []InteractionType{InteractionTypeChat, InteractionTypeCall}
	assert.True(t, base.StructureEqual(next), "descriptive edits and another type order keep the structure")

	for name, change := range map[string]func(*Scorecard){
		"scale":            func(s *Scorecard) { crit(s, 0).Max = 4 },
		"interaction type": func(s *Scorecard) { s.Types = []InteractionType{InteractionTypeCall} },
		"group membership": func(s *Scorecard) {
			group(s).Criteria = append(group(s).Criteria, *s.Items[1].Criterion)
			s.Items = slices.Delete(s.Items, 1, 2)
		},
		"moved out of group": func(s *Scorecard) {
			s.Items = append(s.Items, Item{Criterion: &group(s).Criteria[0]})
			group(s).Criteria = nil
		},
		"group added": func(s *Scorecard) { s.Items = append(s.Items, Item{Group: &Group{ID: uuid.New(), Name: "x"}}) },
		"item order":  func(s *Scorecard) { s.Items[0], s.Items[1] = s.Items[1], s.Items[0] },
	} {
		next := clone()
		change(next)
		assert.False(t, base.StructureEqual(next), name)
	}
}

func TestScorecardNormalizeSortsTypes(t *testing.T) {
	s := &Scorecard{Types: []InteractionType{InteractionTypeEmail, InteractionTypeCall}}
	s.Normalize()

	assert.Equal(t, []InteractionType{InteractionTypeCall, InteractionTypeEmail}, s.Types)
}
