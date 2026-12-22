package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Account erasure in a Team's courses and resources, archived ones too: who
// completed what goes; what the person added stays without them, its file
// with it; a text that holds their full name or address is cleared.
func TestAnonymizationClearsTheCoursesAndResources(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	if _, _, err := user.NewService(users).Ensure(ctx, person, user.Profile{Email: "isil.oz@example.test", FirstName: "Işıl", LastName: "Öz"}); err != nil {
		t.Fatal(err)
	}
	course, module, media, named, unnamed, left := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	file, link, note, plain := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO team_courses (id, team_group_id, title, summary, created_by, updated_by, archived_at, archived_by)
			VALUES ($1, gen_random_uuid(), 'Python', 'Anlatan: IŞIL ÖZ', $2, $2, now(), $2)`, []any{course, person}},
		{`INSERT INTO team_course_modules (id, course_id, position, title, summary, created_by, updated_by) VALUES ($1, $2, 1, 'Işıl Öz ile döngüler', 'for', $3, $4)`, []any{module, course, person, other}},
		{`INSERT INTO team_module_progress (id, module_id, user_id, completed_at, source) VALUES (gen_random_uuid(), $1, $2, now(), 'manual'), (gen_random_uuid(), $1, $3, now(), 'task')`, []any{module, person, other}},
		{`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, uploaded_by)
			VALUES ($1, 'ders.pdf', 'application/pdf', 'files/ders.pdf', 8, 'FILE', 'team_resource', 'pending', $2)`, []any{media, person}},
		{`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, uploaded_by)
			VALUES ($1, 'Isil_Oz-sunum.pdf', 'application/pdf', 'files/sunum.pdf', 8, 'FILE', 'team_resource', 'pending', NULL),
				($2, 'isilti.pdf', 'application/pdf', 'files/isilti.pdf', 8, 'FILE', 'team_resource', 'pending', NULL),
				($3, 'isil.oz.pdf', 'application/pdf', 'files/isil.oz.pdf', 8, 'FILE', 'team_resource', 'pending', NULL)`, []any{named, unnamed, left}},
		{`INSERT INTO team_resources (id, team_group_id, kind, title, media_id, created_by) VALUES (gen_random_uuid(), gen_random_uuid(), 'file', 'Sunum', $1, $3),
			(gen_random_uuid(), gen_random_uuid(), 'file', 'Ek', $2, $3)`, []any{named, unnamed, other}},
		{`INSERT INTO team_resources (id, team_group_id, kind, title, media_id, tags, created_by, updated_by) VALUES ($1, gen_random_uuid(), 'file', 'Ders notu', $2, '{işıl öz,cnn}', $3, $3)`, []any{file, media, person}},
		{`INSERT INTO team_resources (id, team_group_id, kind, title, url, created_by, archived_at, archived_by) VALUES ($1, gen_random_uuid(), 'link', 'Işıl Öz sunumu', 'https://x.test/?u=Isil.Oz@example.test', $2, now(), $3)`, []any{link, other, person}},
		{`INSERT INTO team_resources (id, team_group_id, kind, title, note, created_by) VALUES ($1, gen_random_uuid(), 'note', 'Kurulum', 'isil.oz@example.test yazdı', $2)`, []any{note, other}},
		{`INSERT INTO team_resources (id, team_group_id, kind, title, note, tags, created_by) VALUES ($1, gen_random_uuid(), 'note', 'Işıl', 'Öz not', '{cnn}', $2)`, []any{plain, other}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.sql, err)
		}
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	text := func(label, sql string, id uuid.UUID, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, sql, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s %q (%v), want %q", label, got, err, want)
		}
	}
	text("course", `SELECT concat_ws('|', title, summary, created_by, updated_by, archived_by) FROM team_courses WHERE id = $1`, course, "Python|")
	text("module", `SELECT concat_ws('|', title, summary, created_by, updated_by) FROM team_course_modules WHERE id = $1`, module, "[silindi]|for|"+other.String())
	text("progress", `SELECT string_agg(user_id || source, ',') FROM team_module_progress WHERE module_id = $1`, module, other.String()+"task")
	const resource = `SELECT concat_ws('|', title, url, note, array_to_string(tags, ','), created_by, updated_by, archived_by) FROM team_resources WHERE id = $1`
	text("file", resource, file, "Ders notu|||cnn")
	text("link", resource, link, "[silindi]||||"+other.String())
	text("note", resource, note, "Kurulum||||"+other.String())
	text("plain", resource, plain, "Işıl||Öz not|cnn|"+other.String())
	text("a file named after them that is not their upload", `SELECT file_name FROM media WHERE id = $1`, named, "")
	text("a file named after them that its resource let go", `SELECT file_name FROM media WHERE id = $1`, left, "")
	text("a file that names nobody", `SELECT file_name FROM media WHERE id = $1`, unnamed, "isilti.pdf")
	text("their own upload", `SELECT file_name FROM media WHERE id = $1`, media, "")
	text("the file stays linked", `SELECT media_id::text FROM team_resources WHERE id = $1`, file, media.String())
}
