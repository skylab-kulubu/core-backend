package identity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The club membership question (docs/club-members.md; sky_lab_genel
// .scratch/ortak-kutu bilet 11): SkyMail's service account asks, for the
// people it gives a club address to, whether each is a Member (in the
// /UYELER tree), in YK, and whether their account is enabled, and lists YK.
// A platform user read (ADR-0071 karar 3); core decides nothing with it.

const (
	// ClubMembersRoot is the Group whose tree holds the club's Members
	// (CONTEXT.md, Member).
	ClubMembersRoot = "/UYELER"
	// ClubMembersRole is the core client role a service account needs to
	// ask. Only SkyMail's service account holds it.
	ClubMembersRole = "members:read"
	// MaxClubMemberSubs is the most subjects one question names.
	MaxClubMemberSubs = 100
	// MaxClubMembersPage is the most people one page of YK lists.
	MaxClubMembersPage = 200
	// clubMemberReads is how many people are read from Keycloak at once.
	clubMemberReads = 4
	// maxYKGroups ends a walk of the YK trees that never ends.
	maxYKGroups = 1000
	// MinClubMemberQuery and MaxClubMemberQuery bound a search's text, in
	// characters: its longest word is at least MinClubMemberQuery long.
	MinClubMemberQuery = 2
	MaxClubMemberQuery = 64
	// MaxClubMemberSearch is the most Members one search answers.
	MaxClubMemberSearch = 20
	// clubMemberSearchCandidates is how many people one search takes from
	// each of its two sources (core's rows, Keycloak's user search) before
	// it asks whose Members they are.
	clubMemberSearchCandidates = 25
)

var (
	// ErrClubMembersInvalid is a question that cannot be asked: no subject,
	// too many, one twice, the nil id, or a page size out of range.
	ErrClubMembersInvalid = errors.New("identity: club members question invalid")
	// ErrClubMembersUnavailable is a question Keycloak or core's own rows
	// could not answer, or a ClubMembers that is not configured. No error
	// names a person.
	ErrClubMembersUnavailable = errors.New("identity: club members unavailable")
	// ErrClubMembersUnreachable is an ErrClubMembersUnavailable that got no
	// answer from Keycloak: a read timed out or was cancelled, its
	// connection failed, or Keycloak (or the proxy before it) answered 5xx.
	// Every other person's read would fail the same way.
	ErrClubMembersUnreachable = fmt.Errorf("%w: keycloak unreachable", ErrClubMembersUnavailable)
)

// ClubMemberDirectory is what ClubMembers reads from Keycloak.
type ClubMemberDirectory interface {
	GetUser(ctx context.Context, id uuid.UUID) (Person, error)
	GroupsForUser(ctx context.Context, userID uuid.UUID) ([]Group, error)
	GetGroup(ctx context.Context, idOrPath string) (Group, error)
	Subgroups(ctx context.Context, groupID string) ([]Group, error)
	Members(ctx context.Context, groupID string) ([]Person, error)
	SearchUsers(ctx context.Context, query string, limit int) ([]Person, error)
}

// ClubMemberAccounts is core's own account state (user.Store's Accounts):
// a person being erased or erased is no person to answer for.
type ClubMemberAccounts interface {
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
	// SearchNames is the active rows whose given or family name, folded
	// (user.FoldName), starts with prefix: the name search's candidates
	// core holds a row for.
	SearchNames(ctx context.Context, prefix string, limit int) ([]user.User, error)
}

// ClubMemberStatus is one person's answer. Found false says nothing else:
// Keycloak does not know the subject, it is a service account, the
// deleted-user placeholder, or core has erased the person (an anonymized row,
// or a deletion marker with no row). Erasing is a person core is erasing (a
// deletion request is open, or the row is deletion pending): found, and
// nothing else read: Member, YK and Enabled false, no names. Their access is
// already closed and core shows nobody it is erasing (GetUser answers them
// as erased), so neither Keycloak nor a last known value is read for them;
// the erasure is not finished, so the answer is not "not found" either.
// FirstName and LastName are set only for a Member or a YK member (an
// address is suggested from them); never an address, a Group path or a
// count.
type ClubMemberStatus struct {
	Sub       uuid.UUID
	Found     bool
	Erasing   bool
	Member    bool
	YK        bool
	Enabled   bool
	FirstName string
	LastName  string
	// SchoolEmail is the person's school e-mail masked (MaskEmail), on a
	// search's answer only: to tell two people of the same name apart.
	SchoolEmail string
}

// ClubMembers answers the club membership question.
type ClubMembers struct {
	dir      ClubMemberDirectory
	accounts ClubMemberAccounts
	ykRoots  []string
}

// NewClubMembers answers from dir and accounts. YK is every Privileged root
// of roots whose last segment is YK (authz.RootLabel): /YK and /UYELER/YK by
// default.
func NewClubMembers(dir ClubMemberDirectory, accounts ClubMemberAccounts, roots []string) *ClubMembers {
	var yk []string
	for _, root := range roots {
		if authz.RootLabel(root) == "YK" {
			yk = append(yk, root)
		}
	}
	return &ClubMembers{dir: dir, accounts: accounts, ykRoots: yk}
}

// Enabled reports whether the question can be asked.
func (c *ClubMembers) Enabled() bool {
	return c != nil && c.dir != nil && c.accounts != nil
}

var (
	errKeycloakUserRead   = errors.New("keycloak user read failed")
	errKeycloakGroupsRead = errors.New("keycloak user groups read failed")
	errKeycloakSearch     = errors.New("keycloak user search failed")
	errCoreSearch         = errors.New("core name search failed")
)

func unavailable(what string, err error) error {
	return fmt.Errorf("%w: %s: %v", ErrClubMembersUnavailable, what, err)
}

// keycloakUnavailable is a failed Keycloak read of what, told by cause (err's
// own text is not carried: it can quote the admin URL, and so the subject),
// ErrClubMembersUnreachable when err is no answer from Keycloak.
func keycloakUnavailable(what string, cause, err error) error {
	if keycloakUnreachable(err) {
		return fmt.Errorf("%w: %s: %v", ErrClubMembersUnreachable, what, cause)
	}
	return unavailable(what, cause)
}

// keycloakUnreachable reports whether err is no answer from Keycloak: the
// read's context ended, the request failed before a response (gocloak gives
// that code 0), or the answer was 5xx.
func keycloakUnreachable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var api *gocloak.APIError
	if errors.As(err, &api) && api != nil {
		return api.Code == 0 || api.Code >= 500
	}
	var value gocloak.APIError
	if errors.As(err, &value) {
		return value.Code == 0 || value.Code >= 500
	}
	return false
}

// isClubMember reports whether path is the members' tree or under it.
func isClubMember(path string) bool {
	return path == ClubMembersRoot || strings.HasPrefix(path, ClubMembersRoot+"/")
}

// Resolve answers each of subs, in order (1 to MaxClubMemberSubs, each
// once). Read now: core's account state from its rows, then, for a person
// core is not erasing or has not erased, the person and their direct Groups
// from Keycloak. Member is a Group in the /UYELER tree, YK a
// Group in a YK root's tree (a Group only named YK elsewhere is not);
// Enabled is Keycloak's flag. A read that fails fails the whole question.
func (c *ClubMembers) Resolve(ctx context.Context, subs []uuid.UUID) ([]ClubMemberStatus, error) {
	if !c.Enabled() {
		return nil, ErrClubMembersUnavailable
	}
	if len(subs) == 0 || len(subs) > MaxClubMemberSubs {
		return nil, ErrClubMembersInvalid
	}
	seen := make(map[uuid.UUID]bool, len(subs))
	for _, sub := range subs {
		if sub == uuid.Nil || seen[sub] {
			return nil, ErrClubMembersInvalid
		}
		seen[sub] = true
	}
	accounts, err := c.accounts.Accounts(ctx, subs)
	if err != nil {
		return nil, unavailable("account state", err)
	}
	out := make([]ClubMemberStatus, len(subs))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	work := make(chan int)
	for range clubMemberReads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				status, err := c.read(ctx, subs[i])
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
					continue
				}
				out[i] = status
			}
		}()
	}
	for i, sub := range subs {
		out[i].Sub = sub
		account := accounts[sub]
		switch {
		case sub == user.DeletedSubject:
			continue
		case erasing(account):
			out[i].Found, out[i].Erasing = true, true
			continue
		case account.Blocked:
			// Erased: anonymized, or a deletion marker with no row.
			continue
		}
		work <- i
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// erasing reports whether core is erasing the person and has not finished:
// a deletion request is open or the row is deletion pending, and the row is
// not anonymized yet.
func erasing(a user.Account) bool {
	return a.Blocked && a.Stored && a.User.AccountState != user.AccountAnonymized
}

// read is one person's answer from Keycloak.
func (c *ClubMembers) read(ctx context.Context, sub uuid.UUID) (ClubMemberStatus, error) {
	status := ClubMemberStatus{Sub: sub}
	if ctx.Err() != nil {
		return status, keycloakUnavailable("person", ctx.Err(), ctx.Err())
	}
	// A Keycloak error about one person can quote the admin URL, and so
	// the subject: neither read's error text is carried, only that it
	// failed.
	person, err := c.dir.GetUser(ctx, sub)
	switch {
	case errors.Is(err, ErrNotFound):
		return status, nil
	case err != nil:
		return status, keycloakUnavailable("person", errKeycloakUserRead, err)
	case person.ServiceAccount:
		return status, nil
	}
	groups, err := c.dir.GroupsForUser(ctx, sub)
	switch {
	case errors.Is(err, ErrNotFound):
		// Deleted between the two reads.
		return status, nil
	case err != nil:
		return status, keycloakUnavailable("groups", errKeycloakGroupsRead, err)
	}
	status.Found, status.Enabled = true, person.Enabled
	status.Member, status.YK = c.classify(groups)
	if status.Member || status.YK {
		status.FirstName, status.LastName = person.FirstName, person.LastName
	}
	return status, nil
}

// classify reports whether direct Groups make a person a Member (a Group in
// the /UYELER tree) and in YK (a Group in a YK root's tree; a Group only
// named YK elsewhere is not).
func (c *ClubMembers) classify(groups []Group) (member, yk bool) {
	for _, g := range groups {
		if isClubMember(g.Path) {
			member = true
		}
		if authz.PrivilegedRoot(c.ykRoots, g.Path) != "" {
			yk = true
		}
	}
	return member, yk
}

// searchWords are the words of a search: runs of letters and digits, as
// written. Anything else (Keycloak's * and ", punctuation) only separates
// them.
func searchWords(q string) []string {
	return strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Search answers, for a person choosing whom to give a club address,
// the Members whose names hold every word of q, at most limit (1 to
// MaxClubMemberSearch), by family name, given name and subject. q is at
// most MaxClubMemberQuery characters and its longest word at least
// MinClubMemberQuery.
//
// The candidates come from two places, each at most
// clubMemberSearchCandidates: core's own rows whose given or family name,
// folded, starts with the longest word, folded (user.SearchNames, through
// its indexes: "kivanc" finds "Kıvanç"), and Keycloak's user search for the
// longest word as written, anywhere in the name (Keycloak does not fold; it
// finds a person core has no row for). Every candidate's name, as Keycloak
// has it, must then hold every word, folded (foldSearch), never matched on
// an e-mail or a username. Read now: core's account state, then, until
// limit Members are found, each candidate's direct Groups (and, for one
// only core's rows found, the person from Keycloak: the name and the
// enabled flag are Keycloak's). Only an enabled Member core is not erasing
// and has not erased is answered, with the names, YK, Enabled and their
// school e-mail masked (MaskEmail: the first letter and the domain, to tell
// two people of the same name apart); never an address in full, a Group
// path or a count. A read that fails fails the whole search.
func (c *ClubMembers) Search(ctx context.Context, q string, limit int) ([]ClubMemberStatus, error) {
	if !c.Enabled() {
		return nil, ErrClubMembersUnavailable
	}
	var words []string
	longest := ""
	for _, w := range searchWords(q) {
		if utf8.RuneCountInString(w) > utf8.RuneCountInString(longest) {
			longest = w
		}
		words = append(words, foldSearch(w))
	}
	if utf8.RuneCountInString(strings.TrimSpace(q)) > MaxClubMemberQuery ||
		utf8.RuneCountInString(longest) < MinClubMemberQuery || limit < 1 || limit > MaxClubMemberSearch {
		return nil, ErrClubMembersInvalid
	}
	nameMatches := func(first, last string) bool {
		name := foldSearch(strings.TrimSpace(first + " " + last))
		for _, w := range words {
			if !strings.Contains(name, w) {
				return false
			}
		}
		return true
	}
	usable := func(p Person) bool {
		return p.ID != uuid.Nil && p.ID != user.DeletedSubject && !p.ServiceAccount &&
			!strings.HasPrefix(strings.ToLower(p.Username), serviceAccountPrefix)
	}
	type candidate struct {
		person Person
		// fromKeycloak: the person as Keycloak has them (names, enabled);
		// otherwise core's row, read from Keycloak before it is answered.
		fromKeycloak bool
		key          string
	}
	byID := map[uuid.UUID]*candidate{}
	var order []uuid.UUID
	add := func(p Person, fromKeycloak bool) {
		if !usable(p) || !nameMatches(p.FirstName, p.LastName) {
			return
		}
		if fromKeycloak && !p.Enabled {
			return
		}
		if existing, ok := byID[p.ID]; ok {
			if fromKeycloak && !existing.fromKeycloak {
				existing.person, existing.fromKeycloak = p, true
			}
			return
		}
		byID[p.ID] = &candidate{person: p, fromKeycloak: fromKeycloak}
		order = append(order, p.ID)
	}
	rows, err := c.accounts.SearchNames(ctx, longest, clubMemberSearchCandidates)
	if err != nil {
		return nil, unavailable("name search", errCoreSearch)
	}
	found, err := c.dir.SearchUsers(ctx, keycloakInfix(longest), clubMemberSearchCandidates)
	if err != nil {
		// Keycloak's error can quote the search: not carried.
		return nil, unavailable("search", errKeycloakSearch)
	}
	for _, p := range found {
		add(p, true)
	}
	for _, u := range rows {
		add(Person{ID: u.ID, FirstName: u.FirstName, LastName: u.LastName, Username: u.Username}, false)
	}
	if len(order) == 0 {
		return []ClubMemberStatus{}, nil
	}
	accounts, err := c.accounts.Accounts(ctx, order)
	if err != nil {
		return nil, unavailable("account state", err)
	}
	candidates := make([]candidate, 0, len(order))
	for _, id := range order {
		cand := *byID[id]
		// Erasing or erased: core shows nobody it is erasing.
		if accounts[id].Blocked {
			continue
		}
		cand.key = foldSearch(cand.person.LastName) + "\x00" + foldSearch(cand.person.FirstName) + "\x00" + id.String()
		candidates = append(candidates, cand)
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return strings.Compare(a.key, b.key) })
	out := make([]ClubMemberStatus, 0, limit)
	for start := 0; start < len(candidates) && len(out) < limit; start += clubMemberReads {
		batch := candidates[start:min(start+clubMemberReads, len(candidates))]
		statuses := make([]*ClubMemberStatus, len(batch))
		failed := make([]bool, len(batch))
		var wg sync.WaitGroup
		for i, cand := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				person := cand.person
				if !cand.fromKeycloak {
					// A Keycloak error can quote the subject: not carried.
					read, err := c.dir.GetUser(ctx, person.ID)
					switch {
					case errors.Is(err, ErrNotFound):
						return
					case err != nil:
						failed[i] = true
						return
					}
					if !usable(read) || !read.Enabled || !nameMatches(read.FirstName, read.LastName) {
						return
					}
					person = read
				}
				groups, err := c.dir.GroupsForUser(ctx, person.ID)
				switch {
				case errors.Is(err, ErrNotFound):
					// Deleted since the search.
					return
				case err != nil:
					failed[i] = true
					return
				}
				member, yk := c.classify(groups)
				if !member {
					return
				}
				status := &ClubMemberStatus{
					Sub: person.ID, Found: true, Member: true, YK: yk, Enabled: true,
					FirstName: person.FirstName, LastName: person.LastName,
				}
				if school := strings.TrimSpace(accounts[person.ID].User.SchoolEmail); school != "" {
					status.SchoolEmail = MaskEmail(school)
				}
				statuses[i] = status
			}()
		}
		wg.Wait()
		if slices.Contains(failed, true) {
			return nil, unavailable("person or groups", errKeycloakGroupsRead)
		}
		for _, s := range statuses {
			if s != nil && len(out) < limit {
				out = append(out, *s)
			}
		}
	}
	return out, nil
}

// YK lists everyone in a YK root's tree, each once, by subject (lower-case
// string order), after the subject after (uuid.Nil: from the start), at
// most limit (1 to MaxClubMembersPage). next is the page's last subject
// when more follow, else uuid.Nil. Each row is Found and YK, with the names
// and Enabled; Member is not read here (Resolve answers it). A person core
// is erasing or has erased and a service account are left out; a YK root
// Keycloak does not have lists nobody. Read now; a read that fails is no
// list.
func (c *ClubMembers) YK(ctx context.Context, after uuid.UUID, limit int) ([]ClubMemberStatus, uuid.UUID, error) {
	if !c.Enabled() {
		return nil, uuid.Nil, ErrClubMembersUnavailable
	}
	if limit < 1 || limit > MaxClubMembersPage {
		return nil, uuid.Nil, ErrClubMembersInvalid
	}
	people := map[uuid.UUID]ClubMemberStatus{}
	seenGroups := map[string]bool{}
	for _, root := range c.ykRoots {
		g, err := c.dir.GetGroup(ctx, root)
		switch {
		case errors.Is(err, ErrNotFound) || (err == nil && g.Path != root):
			continue
		case err != nil:
			return nil, uuid.Nil, unavailable("YK root", err)
		}
		queue := []Group{g}
		for len(queue) > 0 {
			group := queue[0]
			queue = queue[1:]
			if seenGroups[group.ID] {
				continue
			}
			seenGroups[group.ID] = true
			if len(seenGroups) > maxYKGroups {
				return nil, uuid.Nil, unavailable("YK tree", errors.New("too many Groups"))
			}
			members, err := c.dir.Members(ctx, group.ID)
			if err != nil {
				return nil, uuid.Nil, unavailable("YK members", err)
			}
			for _, p := range members {
				if p.ServiceAccount || p.ID == uuid.Nil || p.ID == user.DeletedSubject {
					continue
				}
				people[p.ID] = ClubMemberStatus{
					Sub: p.ID, Found: true, YK: true, Enabled: p.Enabled,
					FirstName: p.FirstName, LastName: p.LastName,
				}
			}
			children, err := c.dir.Subgroups(ctx, group.ID)
			if err != nil {
				return nil, uuid.Nil, unavailable("YK subgroups", err)
			}
			queue = append(queue, children...)
		}
	}
	ids := make([]uuid.UUID, 0, len(people))
	for id := range people {
		ids = append(ids, id)
	}
	accounts, err := c.accounts.Accounts(ctx, ids)
	if err != nil {
		return nil, uuid.Nil, unavailable("account state", err)
	}
	rows := make([]ClubMemberStatus, 0, len(people))
	for id, row := range people {
		if accounts[id].Blocked {
			continue
		}
		if after != uuid.Nil && id.String() <= after.String() {
			continue
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b ClubMemberStatus) int {
		return strings.Compare(a.Sub.String(), b.Sub.String())
	})
	if len(rows) <= limit {
		return rows, uuid.Nil, nil
	}
	rows = rows[:limit]
	return rows, rows[limit-1].Sub, nil
}

// maxClubTreeGroups ends a walk of the club's trees that never ends.
const maxClubTreeGroups = 5000

// ClubTreeMember is one person a walk of the club's trees found: in the
// /UYELER tree (Member), in a YK root's tree (YK), and whether core is
// erasing them (their account state, as Resolve reads it). Ids and flags
// only.
type ClubTreeMember struct {
	Sub     uuid.UUID
	Member  bool
	YK      bool
	Erasing bool
	// Disabled is Keycloak's enabled flag off, as the Group's member list
	// gives it (no read of its own).
	Disabled bool
}

// Tree is everyone in the /UYELER tree or a YK root's tree, read now from
// Keycloak (every Group's direct members), each once, by subject: the
// hourly pass of core's member events (docs/core-events.md) compares it
// with what it recorded. A service account, the deleted-user placeholder
// and a person core has erased are left out; a person core is erasing is
// Erasing. A missing YK root lists nobody; a missing /UYELER is an error
// (the tree that holds every Member cannot be absent), as is any read that
// fails: no partial answer.
func (c *ClubMembers) Tree(ctx context.Context) ([]ClubTreeMember, error) {
	if !c.Enabled() {
		return nil, ErrClubMembersUnavailable
	}
	people := map[uuid.UUID]*ClubTreeMember{}
	seen := map[string]bool{}
	// A YK root under /UYELER (/UYELER/YK) was read on the first walk:
	// its Groups' members and children are read once.
	membersOf := map[string][]Person{}
	childrenOf := map[string][]Group{}
	walk := func(root string, required bool, mark func(*ClubTreeMember)) error {
		g, err := c.dir.GetGroup(ctx, root)
		switch {
		case (errors.Is(err, ErrNotFound) || (err == nil && g.Path != root)) && !required:
			return nil
		case errors.Is(err, ErrNotFound) || (err == nil && g.Path != root):
			return unavailable("club tree", errors.New("root missing"))
		case err != nil:
			return unavailable("club tree root", err)
		}
		visited := map[string]bool{}
		queue := []Group{g}
		for len(queue) > 0 {
			group := queue[0]
			queue = queue[1:]
			if visited[group.ID] {
				continue
			}
			visited[group.ID] = true
			if !seen[group.ID] {
				seen[group.ID] = true
				if len(seen) > maxClubTreeGroups {
					return unavailable("club tree", errors.New("too many Groups"))
				}
			}
			members, read := membersOf[group.ID]
			if !read {
				members, err = c.dir.Members(ctx, group.ID)
				if err != nil {
					return unavailable("club tree members", err)
				}
				membersOf[group.ID] = members
			}
			for _, p := range members {
				if p.ServiceAccount || p.ID == uuid.Nil || p.ID == user.DeletedSubject {
					continue
				}
				row := people[p.ID]
				if row == nil {
					row = &ClubTreeMember{Sub: p.ID, Disabled: !p.Enabled}
					people[p.ID] = row
				}
				mark(row)
			}
			children, read := childrenOf[group.ID]
			if !read {
				children, err = c.dir.Subgroups(ctx, group.ID)
				if err != nil {
					return unavailable("club tree subgroups", err)
				}
				childrenOf[group.ID] = children
			}
			queue = append(queue, children...)
		}
		return nil
	}
	if err := walk(ClubMembersRoot, true, func(m *ClubTreeMember) { m.Member = true }); err != nil {
		return nil, err
	}
	for _, root := range c.ykRoots {
		if err := walk(root, false, func(m *ClubTreeMember) { m.YK = true }); err != nil {
			return nil, err
		}
	}
	ids := make([]uuid.UUID, 0, len(people))
	for id := range people {
		ids = append(ids, id)
	}
	accounts, err := c.accounts.Accounts(ctx, ids)
	if err != nil {
		return nil, unavailable("account state", err)
	}
	out := make([]ClubTreeMember, 0, len(people))
	for id, row := range people {
		account := accounts[id]
		switch {
		case erasing(account):
			row.Erasing = true
		case account.Blocked:
			continue
		}
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b ClubTreeMember) int {
		return strings.Compare(a.Sub.String(), b.Sub.String())
	})
	return out, nil
}
