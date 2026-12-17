package httputil

import (
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestValidateURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"valid HTTPS", "https://example.com/path", false},
		{"HTTP rejected", "http://example.com/path", true},
		{"javascript scheme rejected", "javascript:alert(1)", true},
		{"data scheme rejected", "data:text/html,<h1>Hi</h1>", true},
		{"FTP rejected", "ftp://example.com/file", true},
		{"empty string", "", true},
		{"no host", "https://", true},
		{"valid with port", "https://example.com:8080/path", false},
		{"valid with query", "https://example.com/path?q=test&a=b", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateURL(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateURL(%q) error = %v, wantErr %v", tt.url, err, tt.wantErr)
			}
		})
	}
}

func TestValidateID(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{"valid movie ID", "movie/free-the-exorcist-hd-75043", false},
		{"valid tv ID", "tv/watch-breaking-bad-39516", false},
		{"valid numeric", "12345", false},
		{"empty", "", true},
		{"path traversal dots", "../../etc/passwd", true},
		{"shell injection semicolon", "123; rm -rf /", true},
		{"shell injection backtick", "123`whoami`", true},
		{"shell injection dollar", "$(cat /etc/passwd)", true},
		{"newline injection", "123\n456", true},
		{"pipe injection", "123|ls", true},
		{"ampersand injection", "123&whoami", true},
		{"too long", string(make([]byte, 300)), true},
		{"spaces", "movie id with spaces", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateID(tt.id)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateID(%q) error = %v, wantErr %v", tt.id, err, tt.wantErr)
			}
		})
	}
}

func TestValidateNumericID(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{"valid", "12345", false},
		{"zero", "0", false},
		{"empty", "", true},
		{"letters", "abc", true},
		{"mixed", "123abc", true},
		{"negative", "-1", true},
		{"decimal", "1.5", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateNumericID(tt.id)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateNumericID(%q) error = %v, wantErr %v", tt.id, err, tt.wantErr)
			}
		})
	}
}

// backslashTraversalExpected returns the expected result for backslash traversal test.
// On Windows, filepath.Base treats \ as separator, so "..\\..\\windows\\system32" → "system32".
// On Unix, \ is not a separator, so the entire string is the base name and gets sanitized.
func backslashTraversalExpected() string {
	if runtime.GOOS == "windows" {
		return "system32"
	}
	return "____windows_system32"
}

func TestSanitizeFilename(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"normal filename", "movie.mkv", "movie.mkv"},
		{"path traversal", "../../etc/passwd", "passwd"},
		{"directory components", "/home/user/secret.txt", "secret.txt"},
		{"shell metacharacters", "movie; rm -rf /.mkv", ".mkv"}, // filepath.Base strips to ".mkv"
		{"null bytes", "movie\x00.mkv", "movie.mkv"},
		{"Windows special chars", "movie<>:\"|?*.mkv", "movie_______.mkv"},
		{"double dots", "movie..mkv", "movie_mkv"},
		{"empty string", "", "untitled"},
		{"just dots", "..", "_"}, // filepath.Base("..") = "..", replacer makes "_"
		{"just dot", ".", "untitled"},
		{"backslash traversal", "..\\..\\windows\\system32", backslashTraversalExpected()},
		{"XSS payload", "<script>alert(1)</script>.mkv", "script_.mkv"}, // filepath.Base handles angle brackets
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeFilename(tt.input)
			if got != tt.expected {
				t.Errorf("SanitizeFilename(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestSafeDownloadPath(t *testing.T) {
	tests := []struct {
		name     string
		dir      string
		filename string
		wantErr  bool
	}{
		{"normal", "/tmp/downloads", "movie.mkv", false},
		{"path traversal attempt", "/tmp/downloads", "../../etc/passwd", false}, // sanitized to "passwd"
		{"shell injection", "/tmp/downloads", "$(whoami).mkv", false},           // sanitized
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, err := SafeDownloadPath(tt.dir, tt.filename)
			if (err != nil) != tt.wantErr {
				t.Errorf("SafeDownloadPath(%q, %q) error = %v, wantErr %v", tt.dir, tt.filename, err, tt.wantErr)
			}
			if err == nil && path == "" {
				t.Error("SafeDownloadPath returned empty path without error")
			}
		})
	}
}

func TestEncodeQuery(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"breaking bad", "breaking-bad"},
		{"the office", "the-office"},
		{"star wars", "star-wars"},
		{"  extra   spaces  ", "extra-spaces"},
		{"special&chars=here", "special&chars=here"},
		{"singleword", "singleword"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := EncodeQuery(tt.input)
			if got != tt.expected {
				t.Errorf("EncodeQuery(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestSanitizeFilenameWindowsRules(t *testing.T) {
	tests := []struct {
		name, input, windows, other string
	}{
		{"reserved device name", "CON", "_CON", "CON"},
		{"reserved name any case", "con", "_con", "con"},
		{"reserved name with extension", "NUL.txt", "_NUL.txt", "NUL.txt"},
		{"reserved COM port", "COM1", "_COM1", "COM1"},
		{"reserved superscript COM port", "COM¹", "_COM¹", "COM¹"},
		{"reserved superscript LPT port with extension", "lpt³.mkv", "_lpt³.mkv", "lpt³.mkv"},
		{"reserved name before a spaced extension", "AUX .mkv", "_AUX .mkv", "AUX .mkv"},
		{"long reserved name stays capped", "CON." + strings.Repeat("a", 300), "_CON." + strings.Repeat("a", 235), "CON." + strings.Repeat("a", 236)},
		{"name that only starts like a device", "Conan", "Conan", "Conan"},
		{"capped reserved name ending at a space", "CON." + strings.Repeat("a", 234) + " b", "_CON." + strings.Repeat("a", 234), "CON." + strings.Repeat("a", 234) + " b"},
		{"capped reserved name backing off a rune to a space", "CON." + strings.Repeat("a", 233) + " é", "_CON." + strings.Repeat("a", 233), "CON." + strings.Repeat("a", 233) + " é"},
		{"reserved name with trailing dots and spaces", "CON. . ", "_CON", "CON. . "},
		{"trailing dot", "Title.", "Title", "Title."},
		{"trailing dots and spaces", "Title. . ", "Title", "Title. . "},
		{"only spaces", "   ", "untitled", "   "},
		{"control characters", "a\tb\nc", "a_b_c", "a\tb\nc"},
		{"unicode", "Amélie 天気の子", "Amélie 天気の子", "Amélie 天気の子"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeFilename(tt.input, "windows"); got != tt.windows {
				t.Errorf("windows: sanitizeFilename(%q) = %q, want %q", tt.input, got, tt.windows)
			}
			if got := sanitizeFilename(tt.input, "linux"); got != tt.other {
				t.Errorf("linux: sanitizeFilename(%q) = %q, want %q", tt.input, got, tt.other)
			}
		})
	}
}

func TestSanitizeFilenameCapsLength(t *testing.T) {
	for _, input := range []string{strings.Repeat("a", 5000), strings.Repeat("語", 5000)} {
		for _, goos := range []string{"windows", "linux"} {
			got := sanitizeFilename(input, goos)
			if len(got) > maxFilenameBytes || len(got) == 0 {
				t.Errorf("%s: len = %d, want 1..%d", goos, len(got), maxFilenameBytes)
			}
			if !utf8.ValidString(got) {
				t.Errorf("%s: truncation split a rune: %q", goos, got[len(got)-4:])
			}
		}
	}
}

func TestSanitizeFilenameKeepsExtensionWhenCapping(t *testing.T) {
	got := sanitizeFilename(strings.Repeat("a", 300)+".srt", "linux")
	if !strings.HasSuffix(got, ".srt") || len(got) > maxFilenameBytes {
		t.Errorf("got %d bytes ending %q, want at most %d ending .srt", len(got), got[len(got)-4:], maxFilenameBytes)
	}
}
