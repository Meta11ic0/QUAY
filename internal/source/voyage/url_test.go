package voyage

import (
	"strings"
	"testing"
)

func TestParseBaseURL(t *testing.T) {
	for _, raw := range []string{DefaultBaseURL, "https://feed.example.com/", "http://[::1]:8787"} {
		u, err := ParseBaseURL(raw)
		if err != nil || u.Path != "" {
			t.Errorf("%q: %v, %v", raw, u, err)
		}
	}
	for _, raw := range []string{
		"https://user:secret@example.com", "https://feed.example.com/api", "https://feed.example.com?",
		"https://feed.example.com#", "https://feed.example.com:0", "https://feed.example.com:99999",
		"http://[feed.example.com]", "http://2001:db8::1:8787", "http://feed.example.com:", "ftp://feed.example.com",
	} {
		if _, err := ParseBaseURL(raw); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("应拒绝基址且不回显凭据：%q: %v", raw, err)
		}
	}
}

func TestValidateIDs(t *testing.T) {
	for _, symbol := range []string{"D14001F4649BOP", "自定义/模拟+标的"} {
		if err := ValidateIDs("one-piece-dev", symbol); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{"", "S"}, {"m", ""}, {"../market", "S"}, {"M", "S"}, {"x/y", "S"}, {"m", "x\ny"}} {
		if err := ValidateIDs(pair[0], pair[1]); err == nil {
			t.Errorf("应拒绝标识：%q", pair)
		}
	}
}
