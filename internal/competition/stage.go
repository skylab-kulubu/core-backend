package competition

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/optional"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Limits of a Stage's Items.
const (
	// MaxItems counts the archived ones too.
	MaxItems         = 100
	MaxItemNameRunes = 200
)

const (
	ErrStrategyUnknown InvalidReason = "strategy_unknown"
	ErrStageConfig     InvalidReason = "stage_config_invalid"
	ErrStageDates      InvalidReason = "stage_dates_invalid"
	// ErrStageNeedsStart is a strategy that counts from the Stage's start,
	// without one.
	ErrStageNeedsStart InvalidReason = "stage_start_required"
	// ErrStageWindow refuses dates that a live verdict is outside of.
	ErrStageWindow InvalidReason = "stage_dates_exclude_verdicts"
	// ErrStageTakesNoItems is an Item or a verdict for a Stage whose
	// strategy has none.
	ErrStageTakesNoItems InvalidReason = "stage_takes_no_items"
	ErrItemKey           InvalidReason = "item_key_invalid"
	ErrItemKeyTaken      InvalidReason = "item_key_taken"
	ErrItemName          InvalidReason = "item_name_invalid"
	ErrItemConfig        InvalidReason = "item_config_invalid"
	ErrItemPosition      InvalidReason = "item_position_invalid"
	ErrTooManyItems      InvalidReason = "too_many_items"
	// ErrUnknownItem is a verdict on an Item that is not a live one of the
	// Stage.
	ErrUnknownItem InvalidReason = "unknown_item"
	ErrVerdict     InvalidReason = "verdict_invalid"
	// ErrVerdictSubtasks is a verdict whose Subtasks the Item cannot give.
	ErrVerdictSubtasks InvalidReason = "verdict_subtasks_invalid"
	// ErrVerdictTime is a verdict from outside the Stage's dates.
	ErrVerdictTime InvalidReason = "verdict_outside_stage"
	// ErrVerdictFuture is a verdict on a submission that is not made yet
	// (verdictClockSkew).
	ErrVerdictFuture InvalidReason = "verdict_in_future"
	// ErrVerdictUntimed is a verdict without its time where now may be long
	// after the contest.
	ErrVerdictUntimed InvalidReason = "verdict_time_required"
)

// verdictClockSkew is how far ahead of ours the clock may be that a
// submission's time was read from.
const verdictClockSkew = 5 * time.Minute

var (
	// ErrStageNotFound is a Stage that is not the Competition's.
	ErrStageNotFound = errors.New("competition: stage not found")
	// ErrItemNotFound is an Item that is not the Stage's, or an archived one
	// where only a live one will do.
	ErrItemNotFound = errors.New("competition: item not found")
	// ErrStageChanged is a change made on another StageInput.ConfigVersion
	// or BasedOn.
	ErrStageChanged = errors.New("competition: the stage changed since it was read")
)

// SettingError is an InvalidReason with the settings at fault, by their path
// in the request.
type SettingError struct {
	Reason InvalidReason
	Fields []string
}

func (e *SettingError) Error() string {
	return e.Reason.Error() + ": " + strings.Join(e.Fields, ", ")
}
func (e *SettingError) Unwrap() error { return e.Reason }

// settingError is a strategy's refusal of the setting at path.
func settingError(reason InvalidReason, path string, err error) error {
	var refused *scoring.SettingError
	if !errors.As(err, &refused) {
		return err
	}
	fields := []string{path}
	if len(refused.Fields) > 0 {
		fields = fields[:0]
		for _, name := range refused.Fields {
			fields = append(fields, path+"."+name)
		}
	}
	return &SettingError{Reason: reason, Fields: fields}
}

// Item is a question of a Stage: what a verdict is on.
type Item struct {
	ID      uuid.UUID `json:"id"`
	StageID uuid.UUID `json:"stageId"`
	// Position is its place in the Stage's list from 1 on, the archived ones
	// counted.
	Position int `json:"position" example:"1"`
	// Key is what the table calls it: one live Item has it, whatever its
	// case.
	Key  string `json:"key" example:"A"`
	Name string `json:"name" example:"Köprüler"`
	// Config is the setting the Stage's strategy reads (itemSchema).
	Config json.RawMessage `json:"config" swaggertype:"object"`
	// ArchivedAt is absent on one that counts: the verdicts on an archived
	// one are kept and not scored.
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// StageInput changes what is given. A new strategy starts without settings
// unless Config comes with it.
type StageInput struct {
	Name     *string
	Strategy *string
	Config   json.RawMessage
	// ClearItemConfigs takes the setting off every live Item, in the same
	// write: the new Config may take another one.
	ClearItemConfigs bool
	// StartsAt and EndsAt are taken off with null.
	StartsAt, EndsAt optional.Field[time.Time]
	// ConfigVersion is the Stage's the change was made on, nil without a
	// check: another one now is ErrStageChanged.
	ConfigVersion *int
	// BasedOn is the UpdatedAt of the Stage the change was made on, as
	// ConfigVersion; it covers who sees the table too, which is no new
	// config version.
	BasedOn *time.Time
	// Visibility and FreezeAt say who sees the table (showTo).
	Visibility *string
	FreezeAt   optional.Field[time.Time]
	// Reason is needed once the change is a rescore (rescoreNeedsReason), or
	// changes who sees the table while the Competition runs or is closed.
	Reason string
}

// ItemInput is a new Item, or what an edit changes; nil keeps.
type ItemInput struct {
	Key    *string
	Name   *string
	Config json.RawMessage
	// Position moves the Item there in the list; the others make room.
	Position *int
	// Archived is an edit's.
	Archived *bool
	Reason   string
}

// StageChange is what a write makes of a Stage and its Items, in place. It is
// decided on them, on the Competition, its Stages included, and on its ledger
// as they are while the store holds the Competition, and says what it changed, a row of
// the lifecycle record each: none when nothing did.
type StageChange func(c Competition, stage *Stage, ledger stageLedger) ([]audit.Data, error)

// VerdictInput is what became of an Entrant's submission to an Item.
type VerdictInput struct {
	EntrantID uuid.UUID
	ItemID    uuid.UUID
	Verdict   scoring.Verdict
	// Subtasks is what a rejected submission got from each subtask of the
	// Item, in their order; none is nothing.
	Subtasks []scoring.Points
	// OccurredAt is when it was submitted; nil is now, while the Stage has an
	// end and the Competition is not closed.
	OccurredAt *time.Time
	// RequestKey is the request's Idempotency-Key: the same author's second
	// verdict with it in the Competition is the first one.
	RequestKey string
}

// VerdictWrite is what the store writes for a VerdictInput, or for a verdict
// that comes back.
type VerdictWrite struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	EntrantID     uuid.UUID
	ItemID        uuid.UUID
	Verdict       scoring.Verdict
	Subtasks      []scoring.Points
	OccurredAt    time.Time
	// Timed is whether OccurredAt is the submission's own, not now.
	Timed bool
	Actor *uuid.UUID
	Basis string
	// RequestHash is the digest of the request's Idempotency-Key, "" without
	// one.
	RequestHash string
	// RestoresID is the revoked row that comes back with Reason; nil for a
	// new verdict.
	RestoresID *uuid.UUID
	Reason     string
}

var emptyConfig = json.RawMessage(`{}`)

// configOf is a setting as it is stored: null and nothing are one without
// settings.
func configOf(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return emptyConfig
	}
	return slices.Clone(trimmed)
}

// sameConfig reports whether two settings say the same, however they are
// written.
func sameConfig(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// momentOf is t as the database keeps it.
func momentOf(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// inUTC is t as momentOf writes it, whatever the zone it was read in.
func inUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return new(t.UTC())
}

func sameMoment(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }

// itemStrategy is the Stage's strategy when it scores Items.
func (st Stage) itemStrategy() (scoring.ItemStrategy, bool) {
	strategy, ok := scoring.Lookup(st.Strategy)
	if !ok {
		return nil, false
	}
	items, ok := strategy.(scoring.ItemStrategy)
	return items, ok
}

func (st Stage) takesItems() bool { _, ok := st.itemStrategy(); return ok }

// verdictStrategy is the Stage's strategy when it scores the verdicts on them.
func (st Stage) verdictStrategy() (scoring.VerdictStrategy, bool) {
	items, _ := st.itemStrategy()
	verdicts, ok := items.(scoring.VerdictStrategy)
	return verdicts, ok
}

func (st Stage) takesVerdicts() bool { _, ok := st.verdictStrategy(); return ok }

// judged reports whether judges score the Stage (docs/competition-judging.md).
func (st Stage) judged() bool { return st.Strategy == scoring.StrategyRubric }

// predicts reports whether files of predictions score the Stage
// (docs/competition-predictions.md).
func (st Stage) predicts() bool { return st.Strategy == scoring.StrategyMetric }

// scoresErrors reports whether the Stage's scores are errors, 0 at best.
func (st Stage) scoresErrors() bool {
	config, err := scoring.ReadMetric(st.Config)
	return st.predicts() && err == nil && config.Metric.Numeric()
}

// scoresAroundZero reports whether the judges' points count as how far they are
// from the judge's mean: about half of the Stage's scores are below 0.
func (st Stage) scoresAroundZero() bool { return st.judged() && scoring.ByZScore(st.Config) }

// closed reports whether how the Entrants stand in the Stage is not for one of
// them who organizes it too, before the first result (seesJudged).
func (st Stage) closed() bool { return st.judged() || st.predicts() }

// flagged reports whether tasks solved by their flags score the Stage
// (docs/competition-flags.md).
func (st Stage) flagged() bool { return st.Strategy == scoring.StrategyCTF }

// liveItems are the Items that count, as the strategy reads them.
func (st Stage) liveItems() []scoring.Item {
	var out []scoring.Item
	for _, item := range st.items {
		if item.ArchivedAt == nil {
			out = append(out, scoring.Item{ID: item.ID, Key: item.Key, Config: item.Config})
		}
	}
	return out
}

func itemIndex(items []Item, id uuid.UUID) int {
	return slices.IndexFunc(items, func(i Item) bool { return i.ID == id })
}

// during reports whether t is within the Stage's dates, both included; a date
// nobody gave is no limit.
func (st Stage) during(t time.Time) bool {
	return (st.StartsAt == nil || !t.Before(*st.StartsAt)) && (st.EndsAt == nil || !t.After(*st.EndsAt))
}

// check is whether the Stage can be scored as it is, with the ledger there
// is.
func (st Stage) check(ledger []Entry) error {
	strategy, ok := scoring.Lookup(st.Strategy)
	if !ok {
		return &SettingError{Reason: ErrStrategyUnknown, Fields: []string{"strategy"}}
	}
	if err := strategy.Validate(st.Config); err != nil {
		return settingError(ErrStageConfig, "config", err)
	}
	if st.StartsAt != nil && st.EndsAt != nil && !st.EndsAt.After(*st.StartsAt) {
		return ErrStageDates
	}
	if st.FreezeAt != nil && !st.during(*st.FreezeAt) {
		return &SettingError{Reason: ErrFreeze, Fields: []string{"freezeAt"}}
	}
	if st.judged() && st.Visibility != VisibilityHidden {
		return &SettingError{Reason: ErrJudgedTable, Fields: []string{"visibility"}}
	}
	items, ok := strategy.(scoring.ItemStrategy)
	if !ok {
		return nil
	}
	if verdicts, ok := st.verdictStrategy(); ok && st.StartsAt == nil && verdicts.NeedsStart(st.Config) {
		return &SettingError{Reason: ErrStageNeedsStart, Fields: []string{"startsAt"}}
	}
	for _, item := range st.liveItems() {
		if err := items.ValidateItem(st.Config, item.Config); err != nil {
			return settingError(ErrItemConfig, "items."+item.Key+".config", err)
		}
	}
	for _, row := range ledger {
		if row.StageID == st.ID && row.Verdict != "" && row.RevokedAt == nil && !st.during(row.OccurredAt) {
			return ErrStageWindow
		}
	}
	return nil
}

var itemKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// checkItem is whether the Item at an index of the Stage's list, its name
// trimmed, can be one of its live ones.
func (st Stage) checkItem(strategy scoring.ItemStrategy, at int) error {
	item := &st.items[at]
	item.Name = strings.TrimSpace(item.Name)
	switch {
	case !itemKeyPattern.MatchString(item.Key):
		return ErrItemKey
	case utf8.RuneCountInString(item.Name) > MaxItemNameRunes || !dbText(item.Name):
		return ErrItemName
	}
	for i, other := range st.items {
		if i != at && other.ArchivedAt == nil && strings.EqualFold(other.Key, item.Key) {
			return ErrItemKeyTaken
		}
	}
	if err := strategy.ValidateItem(st.Config, item.Config); err != nil {
		return settingError(ErrItemConfig, "config", err)
	}
	return nil
}

// placeItem moves the Item at i to the position, from 1 on; nil leaves it.
func placeItem(items []Item, i int, position *int) ([]Item, error) {
	if position == nil {
		return items, nil
	}
	if *position < 1 || *position > len(items) {
		return nil, ErrItemPosition
	}
	item := items[i]
	return slices.Insert(slices.Delete(items, i, i+1), *position-1, item), nil
}

// sameRow reports whether the Item is stored as b is.
func (i Item) sameRow(b Item) bool {
	return i.Key == b.Key && i.Name == b.Name && i.Position == b.Position && sameConfig(i.Config, b.Config) &&
		(i.ArchivedAt == nil) == (b.ArchivedAt == nil)
}

// rescoreNeedsReason reports whether a change of how the Stage is scored
// changes a result somebody may have seen: the Competition runs or is over,
// or there is something in the Stage to score.
func rescoreNeedsReason(status Status, stage Stage, l stageLedger) bool {
	return status == StatusRunning || status == StatusClosed ||
		slices.ContainsFunc(l.entries, func(row Entry) bool { return row.StageID == stage.ID && row.RevokedAt == nil }) ||
		slices.ContainsFunc(l.judged, func(given JudgedScore) bool { return given.StageID == stage.ID && given.RevokedAt == nil }) ||
		l.predicted(stage.ID)
}

// hashItem adds a result on an Item to a result's digest.
func hashItem(w io.Writer, r scoring.ItemResult) {
	accepted := int64(0)
	if r.AcceptedAt != nil {
		accepted = r.AcceptedAt.UnixMicro()
	}
	fmt.Fprintf(w, "item %s %s %t %d %d %d\n", r.ItemID, r.Key, r.Solved, r.Attempts, int64(r.Points), accepted)
	if r.Minute != nil {
		fmt.Fprintf(w, "minute %d\n", *r.Minute)
	}
	for _, p := range r.Subtasks {
		fmt.Fprintf(w, "subtask %d\n", int64(p))
	}
	if r.Judges != nil {
		fmt.Fprintf(w, "judges %d\n", *r.Judges)
	}
	// PenaltyTime is left out: it cannot change without the minute, the
	// attempts or the row's, and older versions have none.
}

// changeStage writes change to the Stage with the caller's right to the
// Competition, in every status that takes a score, and returns the
// Competition as it was. change names the changed fields, those of an Item in
// a row of its own, and says whether they change how the Stage is scored; every
// change but one of who sees the table is a new config version, so a result
// previewed before it is not the one published after.
func (s *service) changeStage(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, reason string,
	change func(stage *Stage, ledger []Entry) (changed []audit.Data, rescore bool, err error)) (Competition, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Competition{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Competition{}, ErrStatus
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxReasonRunes {
		return Competition{}, ErrReasonTooLong
	}
	return c, s.store.ChangeStage(ctx, c.ID, stageID, by, func(c Competition, stage *Stage, ledger stageLedger) ([]audit.Data, error) {
		status, old := c.Status, *stage
		rows, rescore, err := change(stage, ledger.entries)
		rows = slices.DeleteFunc(rows, func(d audit.Data) bool { return len(d.Fields) == 0 })
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		if ledger.predicted(stageID) && !old.scoresPredictionsAs(*stage) {
			return nil, ErrPredictionsExist
		}
		if reason == "" && (rescore && rescoreNeedsReason(status, *stage, ledger) ||
			anyRow(rows, shows) && (status == StatusRunning || status == StatusClosed)) {
			return nil, ErrReasonRequired
		}
		if err := c.fits(*stage, rows); err != nil {
			return nil, err
		}
		if err := c.staysInSeries(c.with(*stage)); err != nil {
			return nil, err
		}
		scored := anyRow(rows, scores)
		if scored {
			stage.ConfigVersion++
		}
		for i := range rows {
			rows[i].StageID, rows[i].Reason = &stageID, reason
			if scored {
				rows[i].ConfigVersion = stage.ConfigVersion
			}
		}
		return rows, nil
	})
}

// with is c with the Stage as it is changed.
func (c Competition) with(changed Stage) Competition {
	c.Stages = slices.Clone(c.Stages)
	if at, err := c.stageAt(changed.ID); err == nil {
		c.Stages[at] = changed
	}
	return c
}

// fits is whether the Stage as it is changed still goes with the others: in
// order when its dates changed, and into the Composite when how it is scored
// did.
func (c Competition) fits(changed Stage, rows []audit.Data) error {
	of := func(names ...string) bool {
		return anyRow(rows, func(fields []string) bool {
			return slices.ContainsFunc(fields, func(f string) bool { return slices.Contains(names, f) })
		})
	}
	at, err := c.stageAt(changed.ID)
	if err != nil || len(c.Stages) < 2 {
		return err
	}
	stages := slices.Clone(c.Stages)
	stages[at] = changed
	if of("startsAt", "endsAt") {
		if err := inOrder(stages); err != nil {
			return err
		}
	}
	if of("strategy", "config") {
		return c.composite().check(stages)
	}
	return nil
}

// Strategies leaves out those that are off. A Stage one of them scores already
// stays one.
func (s *service) Strategies() []string {
	return slices.DeleteFunc(scoring.Keys(), func(key string) bool { return slices.Contains(s.off(), key) })
}

// off are the strategies no Stage can be given now: the judges' while judging
// is (WithJudging), that of files of predictions (WithPredictions) and that of
// tasks solved by their flags (WithFlags).
func (s *service) off() (keys []string) {
	if s.judges == nil {
		keys = append(keys, scoring.StrategyRubric)
	}
	if !s.predictions {
		keys = append(keys, scoring.StrategyMetric)
	}
	if !s.flags {
		keys = append(keys, scoring.StrategyCTF)
	}
	return keys
}

func (s *service) UpdateStage(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in StageInput) (Competition, error) {
	c, err := s.changeStage(ctx, p, id, stageID, in.Reason, func(stage *Stage, ledger []Entry) ([]audit.Data, bool, error) {
		if in.Strategy != nil && *in.Strategy != stage.Strategy && !slices.Contains(s.Strategies(), *in.Strategy) {
			return nil, false, &SettingError{Reason: ErrStrategyUnknown, Fields: []string{"strategy"}}
		}
		if in.ConfigVersion != nil && *in.ConfigVersion != stage.ConfigVersion || in.BasedOn != nil && !in.BasedOn.Equal(stage.UpdatedAt) {
			return nil, false, ErrStageChanged
		}
		old, rows, data := *stage, []audit.Data{}, audit.Data{}
		if in.ClearItemConfigs {
			for i := range stage.items {
				item := &stage.items[i]
				if item.ArchivedAt != nil || sameConfig(item.Config, emptyConfig) {
					continue
				}
				cleared := audit.Data{ItemID: new(item.ID)}
				cleared.Changed("items.config", item.Config, emptyConfig)
				item.Config, rows = emptyConfig, append(rows, cleared)
			}
		}
		if in.Name != nil {
			name, err := cleanName(*in.Name)
			if err != nil {
				return nil, false, err
			}
			if name != old.Name {
				stage.Name, data.Fields = name, append(data.Fields, "name")
			}
		}
		if in.Strategy != nil && *in.Strategy != old.Strategy {
			stage.Strategy, stage.Config = *in.Strategy, emptyConfig
			data.Changed("strategy", old.Strategy, stage.Strategy)
		}
		if in.Config != nil {
			stage.Config = configOf(in.Config)
		}
		if !sameConfig(stage.Config, old.Config) {
			data.Changed("config", old.Config, stage.Config)
		}
		for _, date := range []struct {
			field string
			in    optional.Field[time.Time]
			at    **time.Time
		}{{"startsAt", in.StartsAt, &stage.StartsAt}, {"endsAt", in.EndsAt, &stage.EndsAt}} {
			if !date.in.Set {
				continue
			}
			var at *time.Time
			if !date.in.Null {
				at = new(momentOf(date.in.Value))
			}
			if !sameMoment(at, *date.at) {
				data.Changed(date.field, inUTC(*date.at), at)
				*date.at = at
			}
		}
		rescore := len(rows) > 0 || scores(data.Fields)
		if err := in.showTo(stage, &data); err != nil {
			return nil, false, err
		}
		return append(rows, data), rescore, stage.check(ledger)
	})
	if err != nil {
		return Competition{}, err
	}
	updated, err := s.store.Get(ctx, c.ID)
	return s.answer(ctx, c, updated, err)
}

func (s *service) Items(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) ([]Item, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Items(ctx, c.ID, stageID)
}

// changeItem is changeStage for one Item, and that Item after it.
func (s *service) changeItem(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, reason string,
	change func(stage *Stage, strategy scoring.ItemStrategy, data *audit.Data) (bool, error)) (Item, error) {
	c, err := s.changeStage(ctx, p, id, stageID, reason, func(stage *Stage, _ []Entry) ([]audit.Data, bool, error) {
		strategy, ok := stage.itemStrategy()
		if !ok {
			return nil, false, ErrStageTakesNoItems
		}
		data := audit.Data{ItemID: &itemID}
		rescore, err := change(stage, strategy, &data)
		return []audit.Data{data}, rescore, err
	})
	if err != nil {
		return Item{}, err
	}
	items, err := s.store.Items(ctx, c.ID, stageID)
	if err != nil {
		return Item{}, err
	}
	at := itemIndex(items, itemID)
	if at < 0 {
		return Item{}, ErrItemNotFound
	}
	return items[at], nil
}

func (s *service) CreateItem(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in ItemInput) (Item, error) {
	item := Item{ID: uuid.New(), StageID: stageID, Config: configOf(in.Config)}
	if in.Key != nil {
		item.Key = *in.Key
	}
	if in.Name != nil {
		item.Name = *in.Name
	}
	return s.changeItem(ctx, p, id, stageID, item.ID, in.Reason, func(stage *Stage, strategy scoring.ItemStrategy, data *audit.Data) (bool, error) {
		at := len(stage.items)
		if at >= MaxItems {
			return false, ErrTooManyItems
		}
		stage.items = append(stage.items, item)
		if err := stage.checkItem(strategy, at); err != nil {
			return false, err
		}
		data.Fields = []string{"items"}
		var err error
		stage.items, err = placeItem(stage.items, at, in.Position)
		// Nobody has a verdict on it yet: no score changes.
		return false, err
	})
}

func (s *service) UpdateItem(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, in ItemInput) (Item, error) {
	return s.changeItem(ctx, p, id, stageID, itemID, in.Reason, func(stage *Stage, strategy scoring.ItemStrategy, data *audit.Data) (bool, error) {
		at := itemIndex(stage.items, itemID)
		if at < 0 {
			return false, ErrItemNotFound
		}
		old := stage.items[at]
		item := &stage.items[at]
		if in.Archived != nil && *in.Archived != (old.ArchivedAt != nil) {
			item.ArchivedAt = nil
			if *in.Archived {
				item.ArchivedAt = new(momentOf(time.Now()))
			}
			data.Changed("items.archived", old.ArchivedAt != nil, *in.Archived)
		}
		if old.ArchivedAt != nil && item.ArchivedAt != nil {
			if in.Key != nil || in.Name != nil || in.Config != nil || in.Position != nil {
				return false, ErrItemNotFound
			}
			return false, nil
		}
		if in.Key != nil {
			item.Key = *in.Key
		}
		if in.Name != nil {
			item.Name = *in.Name
		}
		if in.Config != nil {
			item.Config = configOf(in.Config)
		}
		if err := stage.checkItem(strategy, at); err != nil {
			return false, err
		}
		if item.Key != old.Key {
			data.Fields = append(data.Fields, "items.key")
		}
		if item.Name != old.Name {
			data.Fields = append(data.Fields, "items.name")
		}
		rescore := (item.ArchivedAt == nil) != (old.ArchivedAt == nil)
		if !sameConfig(item.Config, old.Config) {
			data.Changed("items.config", old.Config, item.Config)
			rescore = true
		}
		switch {
		case in.Position == nil || *in.Position == at+1:
		// The first criterion tells equal scores apart.
		case stage.judged():
			data.Changed("items.position", at+1, *in.Position)
			rescore = true
		default:
			data.Fields = append(data.Fields, "items.position")
		}
		var err error
		stage.items, err = placeItem(stage.items, at, in.Position)
		return rescore, err
	})
}

// check is whether the verdict may be written to the Stage, the
// Competition's status being what it is.
func (w VerdictWrite) check(status Status, stage Stage) error {
	if !stage.has(w.EntrantID) {
		return ErrNotInStage
	}
	strategy, ok := stage.verdictStrategy()
	if !ok {
		return ErrStageTakesNoItems
	}
	if stage.StartsAt == nil && strategy.NeedsStart(stage.Config) {
		return ErrStageNeedsStart
	}
	at := itemIndex(stage.items, w.ItemID)
	if at < 0 || stage.items[at].ArchivedAt != nil {
		return ErrUnknownItem
	}
	switch {
	// One that comes back is what it was, whatever the Item gives now.
	case w.RestoresID == nil && !strategy.ValidSubtasks(stage.Config, stage.items[at].Config, w.Verdict, w.Subtasks):
		return ErrVerdictSubtasks
	case !w.Timed && (stage.EndsAt == nil || status == StatusClosed):
		return ErrVerdictUntimed
	case !stage.during(w.OccurredAt):
		return ErrVerdictTime
	case w.OccurredAt.After(time.Now().Add(verdictClockSkew)):
		return ErrVerdictFuture
	}
	return nil
}

// prior is the verdict the same request wrote before among rows, the ones its
// author wrote in the Competition with its key; false when there is none. A
// key used for anything else is ErrIdempotencyConflict.
func (w VerdictWrite) prior(rows []Entry) (Entry, bool, error) {
	if len(rows) == 0 {
		return Entry{}, false, nil
	}
	row := rows[0]
	if len(rows) > 1 || row.StageID != w.StageID || row.EntrantID != w.EntrantID || row.ItemID == nil || *row.ItemID != w.ItemID ||
		row.Verdict != w.Verdict || !slices.Equal(row.Subtasks, w.Subtasks) || w.Timed && !row.OccurredAt.Equal(w.OccurredAt) {
		return Entry{}, false, ErrIdempotencyConflict
	}
	return row, true, nil
}

func (s *service) AddVerdict(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in VerdictInput) (Entry, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Entry{}, err
	}
	hash, err := ticket.RequestHash(in.RequestKey)
	if err != nil {
		return Entry{}, err
	}
	if !in.Verdict.Valid() {
		return Entry{}, ErrVerdict
	}
	switch e, err := s.entrant(ctx, c.ID, in.EntrantID); {
	case errors.Is(err, ErrNotFound):
		return Entry{}, ErrUnknownEntrant
	case err != nil:
		return Entry{}, err
	case inEntrant(p, e):
		return Entry{}, ErrOwnEntrant
	}
	w := VerdictWrite{
		CompetitionID: c.ID, StageID: stageID, EntrantID: in.EntrantID, ItemID: in.ItemID, Verdict: in.Verdict, Subtasks: in.Subtasks,
		OccurredAt: momentOf(time.Now()), Actor: lifecycle.ActorID(p.ID), Basis: string(basis), RequestHash: hash,
	}
	if in.OccurredAt != nil {
		w.OccurredAt, w.Timed = momentOf(*in.OccurredAt), true
	}
	if w.Actor == nil {
		w.RequestHash = "" // a key is its author's
	}
	return s.store.AddVerdict(ctx, w)
}

// isBack reports whether the submission of the revoked row counts again: a
// verdict that came back may be revoked and brought back itself, so any live
// row of the ones that came from the same first one is it.
func isBack(rows []Entry, revoked uuid.UUID) bool { return broughtBack(rows)[revoked] }

// broughtBack are the rows whose result counts, by id: the live ones, and the
// revoked ones isBack says it of.
func broughtBack(rows []Entry) map[uuid.UUID]bool {
	restores := map[uuid.UUID]uuid.UUID{}
	for _, row := range rows {
		if row.RestoresID != nil {
			restores[row.ID] = *row.RestoresID
		}
	}
	first := func(id uuid.UUID) uuid.UUID {
		for before, ok := restores[id]; ok; before, ok = restores[id] {
			id = before
		}
		return id
	}
	live, out := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, row := range rows {
		live[first(row.ID)] = live[first(row.ID)] || row.RevokedAt == nil
	}
	for _, row := range rows {
		out[row.ID] = live[first(row.ID)]
	}
	return out
}

// restoreVerdict writes the revoked verdict row again.
func (s *service) restoreVerdict(ctx context.Context, row Entry, replacesID *uuid.UUID, reason string, actor *uuid.UUID, basis string) (Entry, error) {
	if replacesID != nil {
		// The score the caller means to replace is not there.
		return Entry{}, &ScoreChangedError{}
	}
	return s.store.AddVerdict(ctx, VerdictWrite{
		CompetitionID: row.CompetitionID, StageID: row.StageID, EntrantID: row.EntrantID, ItemID: *row.ItemID, Verdict: row.Verdict, Subtasks: row.Subtasks,
		OccurredAt: row.OccurredAt, Timed: true, Actor: actor, Basis: basis, RestoresID: &row.ID, Reason: reason,
	})
}
