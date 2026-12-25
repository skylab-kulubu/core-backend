package commpref

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
)

// AudienceRole is core's client role of the service account that may
// resolve a News send's audience: SkyNotify's (bilet 04). A person's token
// never may, whatever roles it carries.
const AudienceRole = "audience:read"

// AudienceType is who a News send is addressed to.
type AudienceType string

const (
	// AudienceMembers is every Member: everyone in the /UYELER tree, whether
	// they paid a year's fee or not.
	AudienceMembers AudienceType = "members"
	// AudienceYearMembers is the current membership year's members
	// (docs/club-membership.md); in the club's categories, as the Members.
	AudienceYearMembers AudienceType = "year_members"
	// AudienceTeams is the named teams: their members (with their
	// sub-teams'), and the people who follow them or a team above them.
	AudienceTeams AudienceType = "teams"
)

// Visibility is who may read the News record on the web (ADR 0067 karar 2).
// A send never reaches a person the record is not visible to.
type Visibility string

const (
	VisibilityPublic  Visibility = "herkes"
	VisibilityMembers Visibility = "uyeler"
	VisibilityTeams   Visibility = "ekipler"
)

// PrivateVisibilityEnv turns on the private visibilities (uyeler, ekipler):
// the second step of ADR 0067 karar 3. Unset or "off": only herkes is
// accepted (Faz 1, every News record public); "on": all three.
const PrivateVisibilityEnv = "NEWS_AUDIENCE_PRIVATE_VISIBILITY"

// PrivateVisibilityFromEnv reads PrivateVisibilityEnv.
func PrivateVisibilityFromEnv(getenv func(string) string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(getenv(PrivateVisibilityEnv))) {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	}
	return false, fmt.Errorf("%s must be on or off", PrivateVisibilityEnv)
}

const (
	// MaxAudienceTeams is the most teams one request names, either list:
	// every category a recipient enters through must fit one link.
	MaxAudienceTeams = MaxLinkCategories
	// MaxAudiencePage is the largest page of recipients.
	MaxAudiencePage = 500
	// AudienceSnapshotTTL is how long one read of the /UYELER tree's
	// members serves: a live count typed against a form, and the pages of
	// one send, share it.
	AudienceSnapshotTTL = 30 * time.Second
	// audienceReaders bounds the Group member reads in flight.
	audienceReaders = 4
	// audienceReadTimeout bounds one shared read of the snapshot.
	audienceReadTimeout = 30 * time.Second
)

// AudienceStartupLines are the startup log lines of the News audience: its
// state, and a warning while the private visibilities are on, which is
// meant only after inscribed's per-record visibility (F2) and the leak
// tests (duyuru-haber bilet 21) are green.
func AudienceStartupLines(enabled, private bool) []string {
	state := "off"
	if enabled {
		state = "on"
	}
	lines := []string{fmt.Sprintf("news audience: %s (private visibility %t)", state, private)}
	if private {
		lines = append(lines, "WARNING news audience: "+PrivateVisibilityEnv+"=on accepts uyeler and ekipler records; "+
			"turn it on only after inscribed's per-record visibility (F2) is in production and the leak tests (duyuru-haber bilet 21) are green (ADR 0067 karar 3)")
	}
	return lines
}

// ErrVisibilityNotEnabled is uyeler or ekipler while PrivateVisibilityEnv
// is off.
var ErrVisibilityNotEnabled = errors.New("communication preference: private visibility is not enabled")

// AudienceRequest is one News send's audience question.
type AudienceRequest struct {
	Type AudienceType
	// Teams are the teams of an AudienceTeams send, by Group path or id.
	Teams []string
	// SeasonID is the year of an AudienceYearMembers send, refused once it is
	// not today's (ErrYearChanged): the recipients are of the year the sender
	// counted, never of the next one. Only a count may leave it out.
	SeasonID uuid.UUID
	Kind     Kind
	// Visibility is the record's; empty is herkes (the field's absence
	// means public, ADR 0067 karar 3).
	Visibility Visibility
	// VisibilityTeams are the teams an ekipler record is visible to, by
	// Group path or id; with their sub-teams.
	VisibilityTeams []string
	// WithoutAccount adds the current year's members who have no account yet
	// to AudienceMembers and AudienceYearMembers, by the address of their
	// record. Only who can give them an unsubscribe link asks for them.
	WithoutAccount bool
}

// AudienceDirectory is the Keycloak reads of the audience: the Group tree
// and each Group's direct members. Nobody outside /UYELER is read: Faz 1
// mails Members only.
type AudienceDirectory interface {
	ListGroups(ctx context.Context) ([]identity.Group, error)
	AudienceMembers(ctx context.Context, groupID string) ([]identity.AudiencePerson, error)
}

// AudienceAccounts reads core's accounts: a person being erased or erased
// (Blocked) gets no mail, and core's profile name comes first.
type AudienceAccounts interface {
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
}

// Via is how a recipient entered the audience.
type Via string

const (
	// ViaMember: as a Member (members), or as a member of a named team, of
	// a team below it, or of a team above it (Y1: a team's default
	// subscriber gets its sub-teams' mail).
	ViaMember Via = "member"
	// ViaFollower: only by following a named team or a team above it.
	ViaFollower Via = "follower"
)

// Recipient is one person a News send goes to.
type Recipient struct {
	// UserID is absent for a Year member who has no account yet.
	UserID uuid.UUID `json:"userId,omitzero"`
	// Email is the Primary e-mail, as Keycloak has it; without an account the
	// address the membership was recorded with.
	Email string `json:"email"`
	Name  string `json:"name"`
	// Categories are the categories the person entered through that are on
	// for them; the unsubscribe link turns exactly these off.
	Categories []string `json:"categories"`
	Via        Via      `json:"via"`
	// Reason is the mail's "why you got this" line.
	Reason string `json:"reason"`
	// CategoryLabel names the categories for the mail's footer
	// ("AIRLAB · Duyurular").
	CategoryLabel string `json:"categoryLabel"`
	// UnsubscribeURL is absent without an account: there is no preference to
	// turn off, the sender's own link closes the address.
	UnsubscribeURL string `json:"unsubscribeUrl,omitempty"`
	// TurnedOnAt is when the person last turned one of Categories on in the
	// Account Center, that category itself; absent when it is on without that
	// (its default, a team above it, an unsubscribe link taken back). An
	// address closed at the sender before then is open again to these
	// categories.
	TurnedOnAt time.Time `json:"turnedOnAt,omitzero"`
	// AllowedChannels are the channels the person's preferences allow for
	// the send (iletişim-servisi 06): what SkyNotify's POST /v1/notifications
	// takes as allowed_channels. Core keeps preferences for e-mail alone
	// today, and a person whose e-mail is off is not a recipient, so it is
	// ["email"]. The in-app inbox does not look at preferences.
	AllowedChannels []Channel `json:"allowedChannels"`
	// cursor is the recipient's place in the pages: the user id, or the
	// membership record's without an account.
	cursor uuid.UUID
}

// AudienceCounts are the recipients by how they entered: Total is the sum of
// the others.
type AudienceCounts struct {
	Members   int `json:"members"`
	Followers int `json:"followers"`
	// WithoutAccount are the current year's members who have no account yet.
	WithoutAccount int `json:"withoutAccount"`
	Total          int `json:"total"`
}

// AudienceSkipped are the people left out, each counted once, under the
// first reason that held, in this order.
type AudienceSkipped struct {
	// NotMember: a follower in no /UYELER Group. Only Members are mailed.
	NotMember int `json:"notMember"`
	// NotVisible: the record is not visible to them (uyeler: no Member;
	// ekipler: outside the visibility teams, and every follower).
	NotVisible int `json:"notVisible"`
	// Disabled: disabled in Keycloak, or being erased or erased in core.
	Disabled int `json:"disabled"`
	// NoEmail: no Primary e-mail.
	NoEmail int `json:"noEmail"`
	// Unverified: Keycloak has not verified the Primary e-mail, or a Year
	// member's record has an address that an account has without having
	// verified it.
	Unverified int `json:"unverified"`
	// OptedOut: every category they entered through is off for them.
	OptedOut int `json:"optedOut"`
	// DuplicateEmail: another recipient (the lower user id) has the same
	// address, lower-cased.
	DuplicateEmail int `json:"duplicateEmail"`
	// NoAccount: a Year member without an account yet whom the mail does not
	// reach. When the asker did not ask for them
	// (AudienceRequest.WithoutAccount), all of them, on AudienceYearMembers
	// alone; when it did, only those whose record has no address any more.
	NoAccount int `json:"noAccount"`
}

// AudiencePage is one page of an audience.
type AudiencePage struct {
	Counts  AudienceCounts  `json:"counts"`
	Skipped AudienceSkipped `json:"skipped"`
	// Items are the recipients after the cursor, in its order; nil with
	// countOnly.
	Items []Recipient `json:"items,omitempty"`
	// Next is the cursor of the next page, uuid.Nil on the last.
	Next uuid.UUID `json:"-"`
	// Year is AudienceYearMembers' year, nil on the others.
	Year *AudienceYear `json:"-"`
}

// Audience resolves the audience of a News send (bilet 03,
// docs/news-audience.md): who gets it, why, and with which unsubscribe
// link, from the Keycloak tree of the moment and the preferences.
type Audience struct {
	prefs      *Service
	dir        AudienceDirectory
	accounts   AudienceAccounts
	years      YearMembership
	recipients *Recipients
	private    bool
	now        func() time.Time

	mu      sync.Mutex
	cached  *audienceSnapshot
	takenAt time.Time
	reads   singleflight.Group
}

// NewAudience resolves audiences over prefs' preferences and link key.
// private allows the uyeler and ekipler visibilities (PrivateVisibilityEnv).
func NewAudience(prefs *Service, dir AudienceDirectory, accounts AudienceAccounts, private bool) *Audience {
	return &Audience{prefs: prefs, dir: dir, accounts: accounts, private: private, now: time.Now}
}

// SetClock replaces the clock (tests).
func (a *Audience) SetClock(now func() time.Time) { a.now = now }

// Enabled reports whether audiences can be resolved: the preferences are on
// (every recipient needs a signed link).
func (a *Audience) Enabled() bool {
	return a != nil && a.prefs.Enabled() && a.dir != nil && a.accounts != nil
}

// PrivateVisibility reports whether uyeler and ekipler are accepted.
func (a *Audience) PrivateVisibility() bool { return a != nil && a.private }

// audienceSnapshot is the team tree and every person in a /UYELER Group,
// with the /UYELER Group paths they are directly in.
type audienceSnapshot struct {
	tree   *Tree
	people map[uuid.UUID]identity.AudiencePerson
	paths  map[uuid.UUID][]string
}

func (a *Audience) snapshot(ctx context.Context) (*audienceSnapshot, error) {
	now := a.now()
	a.mu.Lock()
	if a.cached != nil && now.Sub(a.takenAt) < AudienceSnapshotTTL {
		snap := a.cached
		a.mu.Unlock()
		return snap, nil
	}
	// An expired snapshot (every Member's address) is dropped now, not
	// kept until the next read succeeds (review F6).
	a.cached = nil
	a.mu.Unlock()
	read, err, _ := a.reads.Do("snapshot", func() (any, error) {
		// The read is shared: one caller giving up must not fail the
		// others waiting on it (review F4).
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), audienceReadTimeout)
		defer cancel()
		snap, err := a.readSnapshot(readCtx)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.cached, a.takenAt = snap, now
		a.mu.Unlock()
		return snap, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamsUnavailable, err)
	}
	return read.(*audienceSnapshot), nil
}

var errNoMembersRoot = errors.New("the Group list has no " + authz.MembersRoot)

func (a *Audience) readSnapshot(ctx context.Context) (*audienceSnapshot, error) {
	groups, err := a.dir.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	var club []identity.Group
	rooted := false
	for _, g := range groups {
		if g.Path == authz.MembersRoot || strings.HasPrefix(g.Path, authz.MembersRoot+"/") {
			club = append(club, g)
			rooted = rooted || g.Path == authz.MembersRoot
		}
	}
	if !rooted {
		return nil, errNoMembersRoot
	}
	members := make([][]identity.AudiencePerson, len(club))
	reads, readCtx := errgroup.WithContext(ctx)
	reads.SetLimit(audienceReaders)
	for i, g := range club {
		reads.Go(func() error {
			people, err := a.dir.AudienceMembers(readCtx, g.ID)
			if errors.Is(err, identity.ErrNotFound) {
				// Deleted since the list was read: it holds nobody.
				return nil
			}
			members[i] = people
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	snap := &audienceSnapshot{
		tree:   NewTree(groups, a.prefs.roots),
		people: map[uuid.UUID]identity.AudiencePerson{},
		paths:  map[uuid.UUID][]string{},
	}
	for i, g := range club {
		for _, p := range members[i] {
			snap.people[p.ID] = p
			snap.paths[p.ID] = append(snap.paths[p.ID], g.Path)
		}
	}
	return snap, nil
}

// teamRef finds a team by its Group path or id.
func (t *Tree) teamRef(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if _, ok := t.teams[ref]; ok {
		return ref, true
	}
	if id, ok := t.byPath[ref]; ok {
		return id, true
	}
	return "", false
}

func (t *Tree) teamRefs(refs []string) ([]string, error) {
	var out []string
	for _, ref := range refs {
		id, ok := t.teamRef(ref)
		if !ok {
			return nil, ErrUnknownTeam
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (r AudienceRequest) check(private, countOnly bool) (Visibility, error) {
	if !r.Kind.valid() {
		return "", ErrInvalid
	}
	switch r.Type {
	case AudienceMembers, AudienceYearMembers:
		if len(r.Teams) != 0 {
			return "", ErrInvalid
		}
	case AudienceTeams:
		if len(r.Teams) == 0 || len(r.Teams) > MaxAudienceTeams {
			return "", ErrInvalid
		}
	default:
		return "", ErrInvalid
	}
	if ofYear := r.Type == AudienceYearMembers; !ofYear && r.SeasonID != uuid.Nil || ofYear && !countOnly && r.SeasonID == uuid.Nil {
		return "", ErrInvalid
	}
	visibility := r.Visibility
	if visibility == "" {
		visibility = VisibilityPublic
	}
	switch visibility {
	case VisibilityPublic, VisibilityMembers:
		if len(r.VisibilityTeams) != 0 {
			return "", ErrInvalid
		}
	case VisibilityTeams:
		if len(r.VisibilityTeams) == 0 || len(r.VisibilityTeams) > MaxAudienceTeams {
			return "", ErrInvalid
		}
	default:
		return "", ErrInvalid
	}
	if visibility != VisibilityPublic && !private {
		return "", ErrVisibilityNotEnabled
	}
	// Once private records exist, a send that does not say its record's
	// visibility could open a private one to the followers: the field is
	// then required (review F2).
	if private && r.Visibility == "" {
		return "", ErrInvalid
	}
	return visibility, nil
}

// candidate is a person who may get the send, before the filters.
type candidate struct {
	person     identity.AudiencePerson
	membership Membership
}

// Resolve answers one page of the audience of req: the recipients after
// the cursor after (uuid.Nil: from the start), at most limit, in its order;
// countOnly answers the counts alone. Every page recomputes the whole
// audience on the snapshot of the moment, so its counts are the whole
// audience's.
func (a *Audience) Resolve(ctx context.Context, req AudienceRequest, after uuid.UUID, limit int, countOnly bool) (AudiencePage, error) {
	if !a.Enabled() {
		return AudiencePage{}, ErrDisabled
	}
	visibility, err := req.check(a.private, countOnly)
	if err != nil {
		return AudiencePage{}, err
	}
	// The year is read on every page: a send that began in one never goes on
	// into the next.
	var page AudiencePage
	var year AudienceYear
	var yearAccounts map[uuid.UUID]bool
	var others []membership.WithoutAccount
	withoutAccount := req.WithoutAccount && req.Type != AudienceTeams && a.years != nil && a.recipients.Enabled()
	switch {
	case req.Type == AudienceYearMembers:
		if year, yearAccounts, others, err = a.yearAudience(ctx, req.SeasonID); err != nil {
			return AudiencePage{}, err
		}
		page.Year = &year
	case withoutAccount:
		// Between two years nobody is a Year member: the Members are sent to
		// all the same.
		if year, _, others, err = a.yearAudience(ctx, uuid.Nil); err != nil && !errors.Is(err, ErrYearNotSet) {
			return AudiencePage{}, err
		}
	}
	if limit <= 0 || limit > MaxAudiencePage {
		limit = MaxAudiencePage
	}
	snap, err := a.snapshot(ctx)
	if err != nil {
		return AudiencePage{}, err
	}
	tree := snap.tree
	targets, err := tree.teamRefs(req.Teams)
	if err != nil {
		return AudiencePage{}, err
	}
	visibleTeams, err := tree.teamRefs(req.VisibilityTeams)
	if err != nil {
		return AudiencePage{}, err
	}

	addressed := addressees{unknown: len(others)}
	if withoutAccount {
		if addressed, err = a.addresseesOf(ctx, snap, req.Kind, others); err != nil {
			return AudiencePage{}, err
		}
	}
	page.Skipped.NoAccount = addressed.unknown
	if req.Type == AudienceYearMembers {
		// Among the Members these accounts are counted by themselves.
		page.Skipped.Unverified = addressed.taken
		for _, id := range addressed.owners {
			yearAccounts[id] = true
		}
	}

	// The candidates: the Members, those of them who are the year's, or
	// everyone in a named team's chain (the team, a team below it, a team
	// above it), and everyone with a choice on a team of a chain.
	candidates := map[uuid.UUID]*candidate{}
	notMember := 0
	for id, p := range snap.people {
		m := tree.Membership(snap.paths[id])
		in := false
		switch req.Type {
		case AudienceMembers:
			in = m.Member
		case AudienceYearMembers:
			in = m.Member && yearAccounts[id]
			delete(yearAccounts, id)
		case AudienceTeams:
			for _, target := range targets {
				in = in || memberVia(tree, m, target) != ""
			}
		}
		if in {
			candidates[id] = &candidate{person: p, membership: m}
		}
	}
	// A Year member whose account is in no /UYELER Group.
	notMember += len(yearAccounts)
	if req.Type == AudienceTeams {
		var chains []string
		for _, target := range targets {
			for _, link := range tree.chain(target) {
				if !slices.Contains(chains, link) {
					chains = append(chains, link)
				}
			}
		}
		choosers, err := a.prefs.store.TeamChoosers(ctx, ChannelEmail, req.Kind, chains)
		if err != nil {
			return AudiencePage{}, err
		}
		for _, id := range choosers {
			if candidates[id] != nil {
				continue
			}
			if p, ok := snap.people[id]; ok {
				m := tree.Membership(snap.paths[id])
				if seesAny(tree, m, targets) {
					candidates[id] = &candidate{person: p, membership: m}
				}
				continue
			}
			// In no /UYELER Group: no Member. Faz 1 mails Members only
			// (SPEC §10.2); a follower who is no Member is Faz 2's
			// subscriber, on a Contact consent (§5.8, K8), not a
			// preference (Karar D7: a Member follows). Counted, never
			// read from Keycloak.
			if seesAny(tree, Membership{}, targets) {
				notMember++
			}
		}
	}

	ids := make([]uuid.UUID, 0, len(candidates))
	for id, c := range candidates {
		// A client's service account is no person: never a recipient, not
		// counted.
		if c.person.ServiceAccount {
			continue
		}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
	accounts, err := a.accounts.Accounts(ctx, ids)
	if err != nil {
		return AudiencePage{}, err
	}
	settings, err := a.prefs.store.ListPeople(ctx, ids)
	if err != nil {
		return AudiencePage{}, err
	}

	page.Skipped.NotMember = notMember
	var recipients []Recipient
	addresses := map[string]bool{}
	for _, id := range ids {
		c := candidates[id]
		m := c.membership
		member := req.Type != AudienceTeams
		for _, target := range targets {
			member = member || memberVia(tree, m, target) != ""
		}
		switch {
		case visibility == VisibilityMembers && !m.Member,
			visibility == VisibilityTeams && (!member || !inAny(m, visibleTeams)):
			page.Skipped.NotVisible++
			continue
		}
		account, stored := accounts[id]
		email := strings.TrimSpace(c.person.Email)
		switch {
		case !c.person.Enabled || id == user.DeletedSubject || (stored && account.Blocked):
			page.Skipped.Disabled++
			continue
		case email == "":
			page.Skipped.NoEmail++
			continue
		case !c.person.EmailVerified:
			page.Skipped.Unverified++
			continue
		}
		r, ok := a.recipient(tree, req, page.Year, targets, visibility, c, ExplicitOf(settings[id], ChannelEmail))
		if !ok {
			page.Skipped.OptedOut++
			continue
		}
		address := strings.ToLower(email)
		if addresses[address] {
			page.Skipped.DuplicateEmail++
			continue
		}
		addresses[address] = true
		r.UserID, r.Email, r.Name, r.cursor = id, email, recipientName(c.person.Person, account), id
		r.TurnedOnAt = turnedOnAt(settings[id], r.Categories)
		recipients = append(recipients, r)
		if r.Via == ViaMember {
			page.Counts.Members++
		} else {
			page.Counts.Followers++
		}
	}
	for _, m := range addressed.free {
		address := normalizeAddress(m.Email)
		switch {
		case visibility != VisibilityPublic:
			// Nobody reads a private record without an account.
			page.Skipped.NotVisible++
			continue
		case addresses[address]:
			page.Skipped.DuplicateEmail++
			continue
		}
		addresses[address] = true
		recipients = append(recipients, Recipient{
			Email: m.Email, Name: m.Name, Categories: []string{Club(req.Kind).String()}, Via: ViaMember,
			Reason: YearMembersReason(year.Label), CategoryLabel: clubLabel(req.Kind), cursor: m.ID,
		})
		page.Counts.WithoutAccount++
	}
	page.Counts.Total = len(recipients)
	if countOnly {
		return page, nil
	}
	slices.SortFunc(recipients, func(x, y Recipient) int { return strings.Compare(x.cursor.String(), y.cursor.String()) })
	start := 0
	if after != uuid.Nil {
		start, _ = slices.BinarySearchFunc(recipients, after, func(r Recipient, id uuid.UUID) int {
			return strings.Compare(r.cursor.String(), id.String())
		})
		if start < len(recipients) && recipients[start].cursor == after {
			start++
		}
	}
	end := min(start+limit, len(recipients))
	page.Items = make([]Recipient, 0, end-start)
	for _, r := range recipients[start:end] {
		r.AllowedChannels = []Channel{ChannelEmail}
		if r.UserID == uuid.Nil {
			page.Items = append(page.Items, r)
			continue
		}
		cats := make([]Category, 0, len(r.Categories))
		for _, raw := range r.Categories {
			cat, err := ParseCategory(raw)
			if err != nil {
				return AudiencePage{}, err
			}
			cats = append(cats, cat)
		}
		link, err := a.prefs.UnsubscribeURL(r.UserID, ChannelEmail, cats)
		if err != nil {
			return AudiencePage{}, err
		}
		r.UnsubscribeURL = link
		page.Items = append(page.Items, r)
	}
	if end < len(recipients) {
		page.Next = recipients[end-1].cursor
	}
	return page, nil
}

// turnedOnAt is when the person last turned one of the categories on for
// e-mail by their own act in the Account Center; zero when they never did.
func turnedOnAt(settings []Setting, categories []string) time.Time {
	var at time.Time
	for _, s := range settings {
		if s.Channel == ChannelEmail && s.Enabled && s.Source == SourceAccountCenter &&
			s.UpdatedAt.After(at) && slices.Contains(categories, s.Category.String()) {
			at = s.UpdatedAt.UTC()
		}
	}
	return at
}

// memberVia is the team of target's chain (target or a team above it) the
// person is in, nearest first; "" when none. A member of a team below
// target is in target (Membership marks every team above a person's own).
// A team above counts only when the person may see target: a hidden team
// reaches its own members alone (O2).
func memberVia(tree *Tree, m Membership, target string) string {
	if !tree.seen(m, target) {
		return ""
	}
	for _, link := range tree.chain(target) {
		if m.Teams[link] {
			return link
		}
	}
	return ""
}

// seesAny reports whether a person with membership m may see one of the
// teams: a choice on a hidden team's chain never makes a follower of it.
func seesAny(tree *Tree, m Membership, teams []string) bool {
	for _, id := range teams {
		if tree.seen(m, id) {
			return true
		}
	}
	return false
}

func inAny(m Membership, teams []string) bool {
	for _, id := range teams {
		if m.Teams[id] {
			return true
		}
	}
	return false
}

// recipient is the person's categories, how they entered and why, or false
// when every category they entered through is off. An ekipler record goes
// through membership only: a follower never gets it (Karar D7).
func (a *Audience) recipient(tree *Tree, req AudienceRequest, year *AudienceYear, targets []string, visibility Visibility, c *candidate, e Explicit) (Recipient, bool) {
	m := c.membership
	var r Recipient
	if req.Type != AudienceTeams {
		cat := Club(req.Kind)
		if !tree.Resolve(e, m, cat).Effective {
			return Recipient{}, false
		}
		r.Categories = []string{cat.String()}
		r.Via, r.Reason = ViaMember, MembersReason
		if year != nil {
			r.Reason = YearMembersReason(year.Label)
		}
		r.CategoryLabel = clubLabel(req.Kind)
		return r, true
	}
	type entry struct {
		team, reason string
		member       bool
	}
	var entries []entry
	for _, target := range targets {
		cat := Team(target, req.Kind)
		v := tree.Resolve(e, m, cat)
		if !v.Effective {
			continue
		}
		if via := memberVia(tree, m, target); via != "" {
			entries = append(entries, entry{team: target, member: true, reason: tree.teams[via].label() + " ekibinde olduğun için"})
			continue
		}
		if visibility == VisibilityTeams {
			continue
		}
		followed := target
		if v.From != "" {
			followed = v.From
		}
		entries = append(entries, entry{team: target, reason: tree.teams[followed].label() + " ekibini takip ettiğin için"})
	}
	if len(entries) == 0 {
		return Recipient{}, false
	}
	// The reason of a membership comes first.
	slices.SortStableFunc(entries, func(x, y entry) int {
		switch {
		case x.member == y.member:
			return 0
		case x.member:
			return -1
		}
		return 1
	})
	var sources []string
	for _, en := range entries {
		r.Categories = append(r.Categories, Team(en.team, req.Kind).String())
		sources = append(sources, tree.teams[en.team].label())
	}
	r.Via, r.Reason = ViaFollower, entries[0].reason
	if entries[0].member {
		r.Via = ViaMember
	}
	r.CategoryLabel = strings.Join(sources, ", ") + " · " + kindLabel(req.Kind)
	return r, true
}

// clubLabel names the club's category of kind for a mail's footer.
func clubLabel(kind Kind) string { return "Kulüp geneli · " + kindLabel(kind) }

// MembersReason is why an AudienceMembers mail came. It says the account, not
// a membership: the send goes to those who did not pay the year's fee too.
const MembersReason = "SKY LAB hesabın olduğu için"

// YearMembersReason is why a mail to the members of the year label came.
func YearMembersReason(label string) string { return label + " yılı üyesi olduğun için" }

// label is how a News mail names the team: "KOD · display_name_tr", the
// code alone without a Turkish name (the membership mail's GroupName,
// teammail).
func (n *TeamNode) label() string {
	if n.DisplayName != "" && n.DisplayName != n.Code {
		return n.Code + " · " + n.DisplayName
	}
	return n.Code
}

// recipientName is core's profile name, Keycloak's when core has none.
func recipientName(p identity.Person, account user.Account) string {
	if account.Stored {
		if name := strings.TrimSpace(strings.TrimSpace(account.User.FirstName) + " " + strings.TrimSpace(account.User.LastName)); name != "" {
			return name
		}
	}
	return strings.TrimSpace(strings.TrimSpace(p.FirstName) + " " + strings.TrimSpace(p.LastName))
}
