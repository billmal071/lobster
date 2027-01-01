package media

import (
	"strings"
	"testing"
)

func TestNormalizeOriginAcceptsAndReducesToSchemeAndHost(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"https://vidrock.to", "https://vidrock.to"},
		{"https://vidrock.to/", "https://vidrock.to"},
		{"https://vidrock.to/embed/tv/1?x=1#f", "https://vidrock.to"},
		{"HTTPS://VidRock.TO", "https://vidrock.to"},
		{"http://localhost:8080/a", "http://localhost:8080"},
		{"https://[::1]:443/", "https://[::1]:443"},
	}
	for _, tc := range cases {
		got, err := NormalizeOrigin(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormalizeOrigin(%q) = %q, %v; want %q, nil", tc.in, got, err, tc.want)
		}
	}
}

func TestNormalizeOriginRejectsUnsafeOrMalformedValues(t *testing.T) {
	for _, in := range []string{
		"https://vidrock.to\r\nX-Injected: 1",
		"https://vidrock.to\nX: 1",
		"https://vidrock.to\x00",
		"https://vid\trock.to",
		"ftp://vidrock.to",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"vidrock.to",
		"//vidrock.to",
		"https://",
		"https:///path",
		"https://user:pw@vidrock.to",
		"https://vidröck.to",
		"https://a,b.example",
		"https://a b.example",
		"https://" + strings.Repeat("a", 300) + ".example",
	} {
		if got, err := NormalizeOrigin(in); err == nil {
			t.Errorf("NormalizeOrigin(%q) = %q, nil; want an error", in, got)
		}
	}
}

func TestOriginHeaderDropsAnInvalidOrigin(t *testing.T) {
	if got := (&Stream{Origin: "https://vidrock.to/x"}).OriginHeader(); got != "https://vidrock.to" {
		t.Errorf("OriginHeader = %q, want the normalised origin", got)
	}
	if got := (&Stream{Origin: "https://vidrock.to\r\nX: 1"}).OriginHeader(); got != "" {
		t.Errorf("OriginHeader = %q, want nothing for an injectable value", got)
	}
	if got := (&Stream{}).OriginHeader(); got != "" {
		t.Errorf("OriginHeader = %q, want nothing when no origin is set", got)
	}
}

func TestNormalizeOriginRejectsEveryControlAndSpaceByteAnywhere(t *testing.T) {
	bad := []byte{0x7f}
	for b := byte(0x00); b <= 0x20; b++ {
		bad = append(bad, b)
	}
	for _, b := range bad {
		c := string([]byte{b})
		for _, in := range []string{
			c + "https://vidrock.to",
			"https://vid" + c + "rock.to",
			"https://vidrock.to" + c,
			"https://vidrock.to/" + c,
			"https://vidrock.to/a" + c + "b?q=" + c,
		} {
			got, err := NormalizeOrigin(in)
			if err == nil {
				t.Errorf("NormalizeOrigin(%q) = %q, nil; want byte 0x%02x rejected", in, got, b)
			}
			for i := 0; i < len(got); i++ {
				if got[i] < 0x21 || got[i] == 0x7f {
					t.Errorf("NormalizeOrigin(%q) output %q contains byte 0x%02x", in, got, got[i])
				}
			}
		}
	}
}

func TestNormalizeOriginRejectsPercentDecodedSeparatorsInAnIPv6Zone(t *testing.T) {
	for _, in := range []string{
		"https://[fe80::1%25eth0%2cX-Test:yes]",
		"https://[fe80::1%25eth0%2C%20X]:443",
		"https://[fe80::1%25eth0]",
	} {
		if got, err := NormalizeOrigin(in); err == nil {
			t.Errorf("NormalizeOrigin(%q) = %q, want an error", in, got)
		}
	}
}
