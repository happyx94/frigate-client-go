package frigate

import (
	"strings"
	"testing"
)

// A rejected base URL must not show a password it carried.
func TestBadBaseURLHidesPassword(t *testing.T) {
	for _, raw := range []string{
		"http://u:s3cret@h/%zz",
		"http://u:s3cret@h:bad/",
		"ftp://u:s3cret@h",
		"http://u:s3cret@",
		"u:s3cret@h:5000",
		"http:/u:s3cret@h",
		"http:u:s3cret@h",
		"http://u:pa/s3cret@h",
		"http://u:s3cret/x@h",
	} {
		_, err := New(raw)
		if err == nil {
			t.Fatalf("New(%q): expected an error", raw)
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error shows the password: %v", err)
		}
	}
}
