package irc

import "testing"

func TestConvertTemp(t *testing.T) {
	for in, want := range map[string]string{
		"100C": "100°C = 212.0°F", "212f": "212°F = 100.0°C", "-40C": "-40°C = -40.0°F",
		" 98.6 F ": "98.6°F = 37.0°C", "0°C": "0°C = 32.0°F",
	} {
		if got, err := convertTemp(in); err != nil || got != want {
			t.Errorf("convertTemp(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "100", "100K", "abcC", "1,2,3C"} {
		if _, err := convertTemp(in); err == nil {
			t.Errorf("convertTemp(%q) want error", in)
		}
	}
}
