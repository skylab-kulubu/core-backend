// Package instagramimport imports the club's past Events from its Instagram
// account (content platform ticket 03, docs/instagram-import.md). It reads
// the plan the local preparation script writes after a person reviewed every
// post (format skylab-instagram-import-plan, version 1) and writes each Event
// through the Event and Media services, as the panel would: published, in
// the past, owned by YK, with no form, no capacity and no mail.
//
// The command is `core-backend import-instagram` (cmd/core-backend). The
// plan's News rows are kept as written for ticket 19, which imports them
// with the same package, pacing and Media upload (Uploader).
package instagramimport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

const (
	// Format and Version are the plan's own: a plan of another format or
	// version is refused (a field that changes meaning raises the version).
	Format  = "skylab-instagram-import-plan"
	Version = 1
	// NamespaceURL names the plan's UUIDv5 namespace (uuid5(NAMESPACE_URL,
	// NamespaceURL)); an Event's id is uuid5(namespace, "event:" + key).
	NamespaceURL = "https://yildizskylab.com/ns/instagram-import"
	// OwnerTeam is every imported Event's Owner team (Yusuf, 2026-12-02):
	// the club's own account posts for the whole club.
	OwnerTeam = "YK"
	// MaxImageBytes is the Event image purposes' limit (10 MiB).
	MaxImageBytes = 10 << 20
	// MaxNameRunes bounds an Event's name as the plan's reviewer did.
	MaxNameRunes = 120
)

// Namespace is the plan's UUIDv5 namespace.
var Namespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte(NamespaceURL))

// EventID is the id of the Event made of the post with key: the same post
// always gives the same Event, so the import runs again without doubling.
func EventID(key string) uuid.UUID {
	return uuid.NewSHA1(Namespace, []byte("event:"+key))
}

// ErrPlan refuses a plan the command cannot import as it is; the message
// lists each problem by the Event's place and id, never its text.
var ErrPlan = errors.New("instagram import: plan refused")

// Plan is a checked plan: what the import writes.
type Plan struct {
	// SHA256 is the plan file's own digest (its bytes), the audit's name
	// for the reviewed decisions.
	SHA256 string
	Events []Event
	// News are the plan's News rows as written: ticket 19 reads them; the
	// Event import only counts them.
	News []json.RawMessage
	// Withheld counts the images left out because the reviewer marked a
	// person in focus without consent.
	Withheld int
}

// Event is one Event of the plan.
type Event struct {
	ID          uuid.UUID
	Key         string
	Name        string
	Description string
	Location    string
	Start       time.Time
	End         *time.Time
	// Teams are the Co-organizer teams' codes (shown as co_organizer).
	Teams   []string
	Cover   *Image
	Gallery []Image
}

// Images are the Event's cover (if any) and gallery images, in order.
func (e Event) Images() []Image {
	var out []Image
	if e.Cover != nil {
		out = append(out, *e.Cover)
	}
	return append(out, e.Gallery...)
}

// Image is an image of the package the plan names.
type Image struct {
	// File is the image's path in the package (medya/<key16>/<NN>.<ext>).
	File string
	// Name is what the Media is called: ig-<folder>-<file name>. A gallery
	// image already on the Event is found again by it, so a run cut off
	// halfway finishes the gallery without doubling it.
	Name        string
	SHA256      string
	Bytes       int64
	ContentType string
}

type rawPlan struct {
	Format      string `json:"format"`
	Version     int    `json:"version"`
	IDNamespace struct {
		UUID string `json:"uuid"`
	} `json:"idNamespace"`
	Events []rawEvent         `json:"events"`
	News   *[]json.RawMessage `json:"news"`
}

type rawEvent struct {
	ID               string     `json:"id"`
	Key              string     `json:"key"`
	Name             string     `json:"name"`
	Description      string     `json:"description"`
	StartDate        string     `json:"startDate"`
	EndDate          *string    `json:"endDate"`
	Location         string     `json:"location"`
	OwnerTeam        string     `json:"ownerTeam"`
	CoOrganizerTeams []string   `json:"coOrganizerTeams"`
	Cover            *rawImage  `json:"cover"`
	Gallery          []rawImage `json:"gallery"`
}

type rawImage struct {
	File             string `json:"file"`
	SHA256           string `json:"sha256"`
	Bytes            int64  `json:"bytes"`
	ContentType      string `json:"contentType"`
	PersonFocus      bool   `json:"personFocus"`
	ConsentConfirmed bool   `json:"consentConfirmed"`
}

var (
	keyPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	teamPattern   = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{0,39}$`)
	// privilegedTeams are the Privileged roots: never a Co-organizer.
	privilegedTeams = map[string]bool{"YK": true, "DK": true, "ADMIN": true}
	contentTypes    = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true, "image/gif": true}
)

// maxCoOrganizerTeams is the Event's own bound (event.MaxCoOrganizerTeams).
const maxCoOrganizerTeams = 10

// ReadPlan parses and checks the plan's bytes. Every Event must be complete
// and in the past at now; nothing is read from the package yet (CheckFiles).
func ReadPlan(data []byte, now time.Time) (Plan, error) {
	sum := sha256.Sum256(data)
	plan := Plan{SHA256: hex.EncodeToString(sum[:])}
	var raw rawPlan
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&raw); err != nil {
		return Plan{}, fmt.Errorf("%w: not JSON: %v", ErrPlan, err)
	}
	if raw.Format != Format || raw.Version != Version {
		return Plan{}, fmt.Errorf("%w: format %q version %d, want %q version %d", ErrPlan, raw.Format, raw.Version, Format, Version)
	}
	if raw.IDNamespace.UUID != Namespace.String() {
		return Plan{}, fmt.Errorf("%w: idNamespace.uuid is not %s", ErrPlan, Namespace)
	}
	if raw.News != nil {
		plan.News = *raw.News
	}
	var problems []string
	problem := func(i int, id, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("event %d (%s): %s", i+1, id, fmt.Sprintf(format, args...)))
	}
	seen := make(map[uuid.UUID]bool, len(raw.Events))
	for i, r := range raw.Events {
		e, withheld, bad := checkEvent(r, now)
		for _, b := range bad {
			problem(i, r.ID, "%s", b)
		}
		if len(bad) > 0 {
			continue
		}
		if seen[e.ID] {
			problem(i, r.ID, "the id is repeated")
			continue
		}
		seen[e.ID] = true
		plan.Events = append(plan.Events, e)
		plan.Withheld += withheld
	}
	if len(problems) > 0 {
		return Plan{}, fmt.Errorf("%w (%d problems):\n  %s", ErrPlan, len(problems), strings.Join(problems, "\n  "))
	}
	return plan, nil
}

// checkEvent checks one Event of the plan: the Event, how many of its
// images are withheld, and what is wrong with it (nothing when it is right).
func checkEvent(r rawEvent, now time.Time) (Event, int, []string) {
	var bad []string
	e := Event{Key: r.Key, Description: strings.TrimSpace(r.Description)}
	if !keyPattern.MatchString(r.Key) {
		bad = append(bad, "key is not 64 lowercase hex digits")
	} else if id, err := uuid.Parse(r.ID); err != nil || id != EventID(r.Key) {
		bad = append(bad, "id is not uuid5(namespace, \"event:\" + key)")
	} else {
		e.ID = id
	}
	e.Name = strings.Join(strings.Fields(r.Name), " ")
	switch n := utf8.RuneCountInString(e.Name); {
	case !utf8.ValidString(r.Name) || n == 0:
		bad = append(bad, "name is empty")
	case n > MaxNameRunes:
		bad = append(bad, fmt.Sprintf("name is longer than %d characters", MaxNameRunes))
	}
	if !utf8.ValidString(r.Description) {
		bad = append(bad, "description is not UTF-8")
	}
	e.Location = strings.Join(strings.Fields(r.Location), " ")
	if e.Location == "" || !utf8.ValidString(r.Location) {
		bad = append(bad, "location is empty")
	}
	if r.OwnerTeam != OwnerTeam {
		bad = append(bad, fmt.Sprintf("ownerTeam is not %s", OwnerTeam))
	}
	start, err := time.Parse(time.RFC3339, r.StartDate)
	switch {
	case err != nil || !strings.HasSuffix(r.StartDate, "Z"):
		bad = append(bad, "startDate is not a UTC time (2023-03-12T16:00:00Z)")
	case !start.Before(now):
		bad = append(bad, "startDate is not in the past")
	default:
		e.Start = start.UTC()
	}
	if r.EndDate != nil {
		end, err := time.Parse(time.RFC3339, *r.EndDate)
		switch {
		case err != nil || !strings.HasSuffix(*r.EndDate, "Z"):
			bad = append(bad, "endDate is not a UTC time or null")
		case !end.Before(now):
			bad = append(bad, "endDate is not in the past")
		case !e.Start.IsZero() && end.Before(e.Start):
			bad = append(bad, "endDate is before startDate")
		default:
			end = end.UTC()
			e.End = &end
		}
	}
	if len(r.CoOrganizerTeams) > maxCoOrganizerTeams {
		bad = append(bad, fmt.Sprintf("more than %d co-organizer teams", maxCoOrganizerTeams))
	}
	for _, code := range r.CoOrganizerTeams {
		switch {
		case !teamPattern.MatchString(code):
			bad = append(bad, fmt.Sprintf("co-organizer team %q is not a Team code", code))
		case privilegedTeams[code]:
			bad = append(bad, fmt.Sprintf("co-organizer team %s is a Privileged root", code))
		case containsFold(e.Teams, code):
			bad = append(bad, fmt.Sprintf("co-organizer team %s is repeated", code))
		default:
			e.Teams = append(e.Teams, code)
		}
	}
	withheld := 0
	image := func(where string, r rawImage) (Image, bool) {
		if r.PersonFocus && !r.ConsentConfirmed {
			withheld++
			return Image{}, false
		}
		img, problem := checkImage(r)
		if problem != "" {
			bad = append(bad, where+": "+problem)
			return Image{}, false
		}
		return img, true
	}
	if r.Cover != nil {
		if img, ok := image("cover", *r.Cover); ok {
			e.Cover = &img
		}
	}
	names := map[string]bool{}
	if e.Cover != nil {
		names[e.Cover.Name] = true
	}
	for i, g := range r.Gallery {
		img, ok := image(fmt.Sprintf("gallery %d", i+1), g)
		if !ok {
			continue
		}
		if names[img.Name] {
			bad = append(bad, fmt.Sprintf("gallery %d: the image is repeated", i+1))
			continue
		}
		names[img.Name] = true
		e.Gallery = append(e.Gallery, img)
	}
	return e, withheld, bad
}

// checkImage checks an image's entry (not its file): a path inside the
// package's medya/ folder, a digest, a size within the purpose's and a type
// the Event image purposes take.
func checkImage(r rawImage) (Image, string) {
	file := r.File
	if !strings.HasPrefix(file, "medya/") || !fs.ValidPath(file) || strings.Contains(file, `\`) {
		return Image{}, "file is not a path under medya/"
	}
	if !digestPattern.MatchString(r.SHA256) {
		return Image{}, "sha256 is not 64 lowercase hex digits"
	}
	if r.Bytes <= 0 || r.Bytes > MaxImageBytes {
		return Image{}, "bytes is not between 1 and 10 MiB"
	}
	if !contentTypes[r.ContentType] {
		return Image{}, fmt.Sprintf("contentType %q is not an image the Event takes", r.ContentType)
	}
	// The name follows the file's path, unique in the package: a merged
	// post's images sit in their own post's folder (medya/<key16>/NN).
	return Image{
		File: file, Name: "ig-" + strings.ReplaceAll(strings.TrimPrefix(file, "medya/"), "/", "-"),
		SHA256: r.SHA256, Bytes: r.Bytes, ContentType: r.ContentType,
	}, ""
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// Package reads the images of the plan's package: only inside its folder,
// never through a link out of it.
type Package struct {
	root *os.Root
}

// OpenPackage opens the package folder (the plan's paket/).
func OpenPackage(dir string) (*Package, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Package{root: root}, nil
}

// Close closes the package folder.
func (p *Package) Close() error { return p.root.Close() }

// Read reads img's file and checks it is the file the plan names: its size,
// its digest and its type by its first bytes.
func (p *Package) Read(img Image) ([]byte, error) {
	f, err := p.root.Open(img.File)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", img.File, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", img.File, err)
	}
	if int64(len(data)) != img.Bytes {
		return nil, fmt.Errorf("%s: %d bytes, the plan says %d", img.File, len(data), img.Bytes)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != img.SHA256 {
		return nil, fmt.Errorf("%s: sha256 differs from the plan's", img.File)
	}
	if sniffed := sniff(data); sniffed != img.ContentType {
		return nil, fmt.Errorf("%s: the file is %q, the plan says %q", img.File, sniffed, img.ContentType)
	}
	return data, nil
}

// CheckFiles reads every image of the plan's Events (Read), puts each
// through the checks and the re-encoding its upload would
// (media.CheckForPurpose, nothing stored), and answers how many and how
// many bytes; the first wrong file stops it.
func (p *Package) CheckFiles(plan Plan) (images int, total int64, err error) {
	check := func(e Event, purpose string, img Image) error {
		data, err := p.Read(img)
		if err == nil {
			err = media.CheckForPurpose(purpose, data)
			if err != nil {
				err = fmt.Errorf("%s: %w", img.File, err)
			}
		}
		if err != nil {
			return fmt.Errorf("event %s: %w", e.ID, err)
		}
		images++
		total += int64(len(data))
		return nil
	}
	for _, e := range plan.Events {
		if e.Cover != nil {
			if err := check(e, media.PurposeEventCover, *e.Cover); err != nil {
				return images, total, err
			}
		}
		for _, img := range e.Gallery {
			if err := check(e, media.PurposeEventGallery, img); err != nil {
				return images, total, err
			}
		}
	}
	return images, total, nil
}

// sniff is the image type by the file's first bytes, "" when none of the
// four.
func sniff(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	}
	return ""
}
