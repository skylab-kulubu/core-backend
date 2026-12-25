package csvtext

import "testing"

// Whatever Escape writes reads back as it was; an apostrophe it did not put
// there stays.
func TestUnescape(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"+905551112233", "0555 123 45 67", "5.1.10", "=1+1", "3 Mart", "Ayşe", "'Ali", "O'Brien", "'", ""} {
		if got := Unescape(Escape(in)); got != in {
			t.Errorf("%q reads back as %q", in, got)
		}
	}
	for in, want := range map[string]string{"'+905551112233": "+905551112233", "'Ali": "'Ali", "''5.1.10": "''5.1.10"} {
		if got := Unescape(in); got != want {
			t.Errorf("%q is read %q, want %q", in, got, want)
		}
	}
}
