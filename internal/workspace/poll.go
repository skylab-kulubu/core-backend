package workspace

import (
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// PollKind is what a poll asks: an opinion on each of its ideas, or a
// choice of one or of several options.
type PollKind string

const (
	PollIdeas  PollKind = "ideas"
	PollSingle PollKind = "single"
	PollMulti  PollKind = "multi"
)

// PollStatus is whether votes are taken.
type PollStatus string

const (
	PollOpen   PollStatus = "open"
	PollClosed PollStatus = "closed"
)

// ResultVisibility is when the counts are shown: at once, or once the poll
// closed (until then only how many people voted, to its managers too).
type ResultVisibility string

const (
	ResultsLive       ResultVisibility = "live"
	ResultsAfterClose ResultVisibility = "after_close"
)

// The votes on an idea; a choice is VoteSupport.
const (
	VoteAgainst = -1
	VoteNeutral = 0
	VoteSupport = 1
)

// The problem codes of polls (docs/team-workspace.md "Polls").
const (
	CodePollClosed      = "poll_closed"
	CodePollNotClosed   = "poll_not_closed"
	CodePollArchived    = "poll_archived"
	CodePollNotArchived = "poll_not_archived"
	// CodePollHasVotes: people voted under the visibility the poll had.
	CodePollHasVotes = "poll_has_votes"
	// CodeOptionsClosed: this poll takes no option from its members.
	CodeOptionsClosed  = "options_closed"
	CodeOptionUnknown  = "option_unknown"
	CodeOptionHasTask  = "option_has_task"
	CodeTooManyOptions = "too_many_options"
	CodeTooFewOptions  = "too_few_options"
	// CodeTooManyOwnOptions: the member added as many options as one may.
	CodeTooManyOwnOptions = "too_many_own_options"
)

// Limits of a poll's fields.
const (
	MaxPollOptions = 100
	// MaxOwnOptions bounds what one member adds to a poll, so nobody fills
	// it alone; its managers are not bound by it.
	MaxOwnOptions        = 10
	MinPollChoices       = 2
	MaxOptionDescription = 2000
	MaxOutcome           = 5000
	MaxPollWeight        = 100
	// MaxPollDays bounds how long a poll is open: the votes are kept until
	// a month past its close.
	MaxPollDays = 366
)

// Weights are what each vote on an idea adds to its score.
type Weights struct {
	Support int `json:"support"`
	Neutral int `json:"neutral"`
	Against int `json:"against"`
}

// DefaultWeights order the ideas unless the poll says otherwise.
var DefaultWeights = Weights{Support: 10, Neutral: 2, Against: -5}

func (w Weights) valid() bool {
	for _, n := range []int{w.Support, w.Neutral, w.Against} {
		if n < -MaxPollWeight || n > MaxPollWeight {
			return false
		}
	}
	return true
}

// WeightsInput are the weights written: one left out keeps the poll's.
type WeightsInput struct {
	Support *int `json:"support"`
	Neutral *int `json:"neutral"`
	Against *int `json:"against"`
}

// over writes in over base.
func (in WeightsInput) over(base Weights) Weights {
	for _, f := range []struct {
		from *int
		to   *int
	}{{in.Support, &base.Support}, {in.Neutral, &base.Neutral}, {in.Against, &base.Against}} {
		if f.from != nil {
			*f.to = *f.from
		}
	}
	return base
}

// Poll is a Team's poll.
type Poll struct {
	ID          uuid.UUID  `json:"id"`
	TeamGroupID uuid.UUID  `json:"teamId"`
	SeasonID    *uuid.UUID `json:"seasonId"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Kind        PollKind   `json:"kind"`
	// Weights are an idea board's; null for a choice, whose score is its
	// count.
	Weights          *Weights         `json:"weights"`
	MembersMayAdd    bool             `json:"membersMayAdd"`
	ResultVisibility ResultVisibility `json:"resultVisibility"`
	ClosesAt         time.Time        `json:"closesAt"`
	Status           PollStatus       `json:"status"`
	ClosedAt         *time.Time       `json:"closedAt"`
	// Outcome is what was decided, written at the close or after it.
	Outcome    string     `json:"outcome"`
	Scope      []string   `json:"scope"`
	CreatedBy  *uuid.UUID `json:"createdBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
	// voters are how many people had voted at the close.
	voters *int
}

// closedBy reports whether the poll takes no vote at now: it was closed, or
// its date is past and the job has not come to it yet.
func (p Poll) closedBy(now time.Time) bool { return p.ClosedAt != nil || !p.ClosesAt.After(now) }

// OptionResult are an option's counts and its score: support times its
// weight and so on; of a choice only support counts, and is the score.
type OptionResult struct {
	Support int `json:"support"`
	Neutral int `json:"neutral"`
	Against int `json:"against"`
	Score   int `json:"score"`
}

func (r *OptionResult) scoreBy(w *Weights) {
	r.Score = r.Support
	if w != nil {
		r.Score = r.Support*w.Support + r.Neutral*w.Neutral + r.Against*w.Against
	}
}

// PollOption is an idea or a choice.
type PollOption struct {
	ID          uuid.UUID  `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Link        string     `json:"link"`
	ProposedBy  PersonName `json:"proposedBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	// Mine is the caller's own vote, −1, 0 or 1; null without one, and
	// once the votes are deleted a month after the close.
	Mine *int `json:"mine"`
	// Result is null while the results are not shown.
	Result *OptionResult `json:"result"`
	// TaskID is the task the option was made into, null once that is
	// archived: another can be made then. Only the poll's managers and
	// Privileged readers read it (null for anyone else).
	TaskID   *uuid.UUID `json:"taskId"`
	pollID   uuid.UUID
	position int
}

// rank orders the options: by score, then by support, then as they were
// added; without results as they were added.
func rank(options []PollOption, results bool) {
	slices.SortStableFunc(options, func(a, b PollOption) int {
		if results && a.Result != nil && b.Result != nil {
			if a.Result.Score != b.Result.Score {
				return b.Result.Score - a.Result.Score
			}
			if a.Result.Support != b.Result.Support {
				return b.Result.Support - a.Result.Support
			}
		}
		return a.position - b.position
	})
}

// PollOptionInput is an option written.
type PollOptionInput struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Link        string `json:"link"`
}

// check reads in; field names the option in a refusal.
func (in PollOptionInput) check(field string) (PollOption, error) {
	out := PollOption{ID: uuid.New(), Title: cleanText(in.Title, false), Description: cleanText(in.Description, true), Link: strings.TrimSpace(in.Link)}
	switch {
	case out.Title == "":
		return PollOption{}, fieldRequired(field + "title")
	case utf8.RuneCountInString(out.Title) > MaxTitle:
		return PollOption{}, fieldTooLong(field+"title", MaxTitle)
	case utf8.RuneCountInString(out.Description) > MaxOptionDescription:
		return PollOption{}, fieldTooLong(field+"description", MaxOptionDescription)
	case out.Link != "" && !validLink(out.Link):
		return PollOption{}, fieldInvalid(field+"link", "a link is an http(s) address of at most 500 characters")
	}
	return out, nil
}

// PollInput is a poll written: a nil field keeps the stored value (a new
// poll takes the defaults). Its kind, scope and first options are the new
// poll's only.
type PollInput struct {
	Title            *string            `json:"title"`
	Description      *string            `json:"description"`
	Kind             *PollKind          `json:"kind"`
	Weights          *WeightsInput      `json:"weights"`
	MembersMayAdd    *bool              `json:"membersMayAdd"`
	ResultVisibility *ResultVisibility  `json:"resultVisibility"`
	ClosesAt         *time.Time         `json:"closesAt"`
	Scope            *[]string          `json:"scope"`
	Options          *[]PollOptionInput `json:"options"`
	// Outcome is a closed poll's only.
	Outcome *string `json:"outcome"`
}

// settings reports whether in changes an open poll's settings.
func (in PollInput) settings() bool {
	return in.Title != nil || in.Description != nil || in.Weights != nil || in.MembersMayAdd != nil || in.ResultVisibility != nil || in.ClosesAt != nil
}

// applyTo writes in's settings over base and checks each at now.
func (in PollInput) applyTo(base Poll, now time.Time) (Poll, error) {
	out := base
	if in.Title != nil {
		out.Title = cleanText(*in.Title, false)
	}
	if in.Description != nil {
		out.Description = cleanText(*in.Description, true)
	}
	if in.Weights != nil {
		if out.Kind != PollIdeas {
			return Poll{}, fieldInvalid("weights", "only an idea board has weights")
		}
		w := in.Weights.over(weightsOf(base))
		if !w.valid() {
			return Poll{}, fieldInvalid("weights", "a weight is from -100 to 100")
		}
		out.Weights = &w
	}
	if in.MembersMayAdd != nil {
		out.MembersMayAdd = *in.MembersMayAdd
	}
	if in.ResultVisibility != nil {
		if *in.ResultVisibility != ResultsLive && *in.ResultVisibility != ResultsAfterClose {
			return Poll{}, fieldInvalid("resultVisibility", "resultVisibility is live or after_close")
		}
		out.ResultVisibility = *in.ResultVisibility
	}
	if in.ClosesAt != nil {
		out.ClosesAt = in.ClosesAt.UTC().Truncate(time.Minute)
		if !out.ClosesAt.After(now) || out.ClosesAt.Sub(now) > MaxPollDays*24*time.Hour {
			return Poll{}, fieldInvalid("closesAt", "a poll closes in the future, within 366 days")
		}
	}
	switch {
	case out.Title == "":
		return Poll{}, fieldRequired("title")
	case utf8.RuneCountInString(out.Title) > MaxTitle:
		return Poll{}, fieldTooLong("title", MaxTitle)
	case utf8.RuneCountInString(out.Description) > MaxDescription:
		return Poll{}, fieldTooLong("description", MaxDescription)
	}
	return out, nil
}

// checkOptions reads a new poll's options: a choice needs two at least,
// unless its members may add them.
func checkOptions(p Poll, in *[]PollOptionInput) ([]PollOption, error) {
	out := []PollOption{}
	if in != nil {
		if len(*in) > MaxPollOptions {
			return nil, tooManyOptions()
		}
		for _, item := range *in {
			o, err := item.check("options.")
			if err != nil {
				return nil, err
			}
			out = append(out, o)
		}
	}
	if p.Kind != PollIdeas && !p.MembersMayAdd && len(out) < MinPollChoices {
		return nil, &ProblemError{Status: http.StatusBadRequest, Code: CodeTooFewOptions, Detail: "a choice needs two options at least",
			Fields: map[string]any{"field": "options", "min": MinPollChoices}}
	}
	return out, nil
}

func tooManyOptions() error {
	return &ProblemError{Status: http.StatusBadRequest, Code: CodeTooManyOptions, Detail: "a poll holds at most 100 options",
		Fields: map[string]any{"field": "options", "max": MaxPollOptions}}
}

func cleanOutcome(s string) (string, error) {
	s = cleanText(s, true)
	if utf8.RuneCountInString(s) > MaxOutcome {
		return "", fieldTooLong("outcome", MaxOutcome)
	}
	return s, nil
}

// PollView is a poll with its options, what the caller may do and their own
// votes. Nothing in it says who voted, or what anybody else did.
type PollView struct {
	Poll
	// Voters is how many people voted.
	Voters int `json:"voters"`
	// ResultsVisible: the options carry their counts.
	ResultsVisible bool            `json:"resultsVisible"`
	Options        []PollOption    `json:"options"`
	Can            map[string]bool `json:"can"`
}

// VoteInput is the caller's vote on an option; a null value takes it back.
// The option is in the body, not in the address: an address is written to
// request logs, and on a choice it would say what the person chose.
type VoteInput struct {
	OptionID *uuid.UUID    `json:"optionId"`
	Value    Nullable[int] `json:"value"`
}

// check reads in for a poll of kind: an idea takes −1, 0 or 1, a choice 1.
func (in VoteInput) check(kind PollKind) error {
	switch {
	case in.OptionID == nil:
		return fieldRequired("optionId")
	case !in.Value.Set:
		return fieldRequired("value")
	case in.Value.Value == nil:
		return nil
	case kind != PollIdeas && *in.Value.Value != VoteSupport:
		return fieldInvalid("value", "a choice is 1, or null to take it back")
	case *in.Value.Value < VoteAgainst || *in.Value.Value > VoteSupport:
		return fieldInvalid("value", "a vote is 1 (support), 0 (neutral) or -1 (against), or null to take it back")
	}
	return nil
}

// CloseInput closes a poll with what was decided.
type CloseInput struct {
	Outcome string `json:"outcome"`
}

// OptionTaskInput makes an option a draft task due at DueAt.
type OptionTaskInput struct {
	DueAt *time.Time `json:"dueAt"`
}
