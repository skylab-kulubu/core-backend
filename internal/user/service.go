package user

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/ytu"
)

type Service interface {
	Ensure(ctx context.Context, id uuid.UUID, profile Profile) (User, bool, error)
	Replace(ctx context.Context, id uuid.UUID, in ProfileUpdate) (User, error)
	Patch(ctx context.Context, id uuid.UUID, in ProfilePatch) (User, error)
	// SetProfilePicture links the Media as the person's profile picture.
	// key is the Media's object key: the address is built from the
	// configured base when the profile is answered, never stored.
	SetProfilePicture(ctx context.Context, id uuid.UUID, mediaID uuid.UUID, key string) (User, error)
	// ClearProfilePicture unlinks the person's own profile picture and reports
	// which media was linked so the caller can release it. A profile without a
	// picture is left untouched and reports nil, so repeating the call is safe.
	// The store refuses an account that is not active before either.
	ClearProfilePicture(ctx context.Context, id uuid.UUID) (*uuid.UUID, error)
}

type service struct {
	store Store
	sync  SkySync
}

func NewService(store Store, syncs ...SkySync) Service {
	s := &service{store: store}
	if len(syncs) > 0 {
		s.sync = syncs[0]
	}
	return s
}

func (s *service) Ensure(ctx context.Context, id uuid.UUID, profile Profile) (User, bool, error) {
	if profile.SkyNumber == "" && s.sync != nil {
		if n, err := s.sync.ReadSkyNumber(ctx, id); err == nil && n != "" {
			profile.SkyNumber = n
		}
	}
	put := func(sky string) (User, bool, error) {
		return s.store.Upsert(ctx, User{
			ID: id, Email: profile.Email, FirstName: profile.FirstName, LastName: profile.LastName,
			Username: profile.Username, SchoolEmail: profile.SchoolEmail, SkyNumber: sky,
		})
	}
	first, created, err := put(profile.SkyNumber)
	if errors.Is(err, ErrConflict) {
		first, created, err = put("")
	}
	if errors.Is(err, ErrConflict) && profile.Email != "" {
		found, e2 := s.store.FindByEmail(ctx, profile.Email)
		if e2 == nil {
			for _, existing := range found {
				if existing.ID != id {
					return existing, false, nil
				}
			}
		}
	}
	if err != nil {
		return User{}, false, err
	}
	u, created, err := s.assignSky(ctx, first, created)
	if err != nil {
		return User{}, false, err
	}
	if p, linked := ytu.FromClaims(profile.University, profile.Department); linked {
		if u, err = s.syncYTU(ctx, u, p); err != nil {
			return User{}, false, err
		}
	}
	return u, created, nil
}

// syncYTU stores what the YTÜ Microsoft login says when it differs from the
// record. Every YTÜ login carries the current values (people change
// department), and most requests change nothing, so it compares first and
// writes only a difference.
func (s *service) syncYTU(ctx context.Context, u User, p ytu.Profile) (User, error) {
	if !ytuDiffers(u, p) {
		return u, nil
	}
	return s.store.SetYTUProfile(ctx, u.ID, p)
}

// ytuDiffers reports whether the record must be written to match the login.
func ytuDiffers(u User, p ytu.Profile) bool {
	return !u.YTULinked || u.University != p.University || u.Faculty != p.Faculty || u.Department != p.Department
}

// ytuEdit decides a self or admin edit of the three YTÜ fields. It reports
// whether the record takes the edited values: a person who is not
// YTÜ-linked edits freely; for a YTÜ-linked person the values follow the
// login, so sending the stored value back is fine and anything else is
// ErrYTUManaged.
func ytuEdit(existing User, university, faculty, department *string) (bool, error) {
	if !existing.YTULinked {
		return true, nil
	}
	same := func(in *string, stored string) bool { return in == nil || strings.TrimSpace(*in) == stored }
	if same(university, existing.University) && same(faculty, existing.Faculty) && same(department, existing.Department) {
		return false, nil
	}
	return false, ErrYTUManaged
}

func (s *service) assignSky(ctx context.Context, first User, created bool) (User, bool, error) {
	if first.SkyNumber != "" {
		return first, created, nil
	}
	assigned := first
	for i := 0; i < 8; i++ {
		n, err := s.store.NextSkyNumber(ctx)
		if err != nil {
			return User{}, false, err
		}
		assigned.SkyNumber = n
		got, _, err := s.store.Upsert(ctx, assigned)
		if err == nil {
			if s.sync != nil {
				_ = s.sync.WriteSkyNumber(ctx, got.ID, got.SkyNumber)
			}
			return got, created, nil
		}
		if !errors.Is(err, ErrConflict) {
			return User{}, false, err
		}
	}
	return User{}, false, ErrSkyNumberContended
}

func (s *service) Replace(ctx context.Context, id uuid.UUID, in ProfileUpdate) (User, error) {
	if in.FirstName == "" {
		return User{}, &InvalidError{Field: "firstName"}
	}
	if in.LastName == "" {
		return User{}, &InvalidError{Field: "lastName"}
	}
	return s.store.UpdateProfile(ctx, id, func(u *User) error {
		editable, err := ytuEdit(*u, &in.University, &in.Faculty, &in.Department)
		if err != nil {
			return err
		}
		u.FirstName = in.FirstName
		u.LastName = in.LastName
		u.Linkedin = in.Linkedin
		if editable {
			u.University = in.University
			u.Faculty = in.Faculty
			u.Department = in.Department
		}
		return nil
	})
}

func (s *service) Patch(ctx context.Context, id uuid.UUID, in ProfilePatch) (User, error) {
	return s.store.UpdateProfile(ctx, id, func(u *User) error {
		editable, err := ytuEdit(*u, in.University, in.Faculty, in.Department)
		if err != nil {
			return err
		}
		set := func(field *string, value *string) {
			if value != nil {
				*field = *value
			}
		}
		set(&u.FirstName, in.FirstName)
		set(&u.LastName, in.LastName)
		set(&u.Linkedin, in.Linkedin)
		if editable {
			set(&u.University, in.University)
			set(&u.Faculty, in.Faculty)
			set(&u.Department, in.Department)
		}
		set(&u.Phone, in.Phone)
		return nil
	})
}

func (s *service) SetProfilePicture(ctx context.Context, id uuid.UUID, mediaID uuid.UUID, key string) (User, error) {
	return s.store.UpdateProfile(ctx, id, func(u *User) error {
		u.ProfilePictureID = &mediaID
		u.ProfilePictureURL = key
		return nil
	})
}

// errNoPicture ends ClearProfilePicture's write of a profile that has none.
var errNoPicture = errors.New("user profile has no picture")

func (s *service) ClearProfilePicture(ctx context.Context, id uuid.UUID) (*uuid.UUID, error) {
	var released *uuid.UUID
	_, err := s.store.UpdateProfile(ctx, id, func(u *User) error {
		if u.ProfilePictureID == nil && u.ProfilePictureURL == "" {
			return errNoPicture
		}
		released = u.ProfilePictureID
		u.ProfilePictureID = nil
		u.ProfilePictureURL = ""
		return nil
	})
	if errors.Is(err, errNoPicture) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return released, nil
}
