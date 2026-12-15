package irc

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// convertTemp accepts . or , as the decimal mark and turns "100C" into "100°C = 212.0°F" and "212F" into "212°F = 100.0°C".
func convertTemp(s string) (string, error) {
	s = strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(s)), "°")
	if s == "" {
		return "", errors.New("empty temperature")
	}
	unit, num := s[len(s)-1], strings.TrimSpace(strings.TrimSuffix(s[:len(s)-1], "°"))
	v, err := strconv.ParseFloat(strings.Replace(num, ",", ".", 1), 64) // 36,6 or 36.6
	if err != nil {
		return "", fmt.Errorf("invalid temperature %q, e.g. 100C or 212F", s)
	}
	switch unit {
	case 'C':
		return fmt.Sprintf("%s°C = %.1f°F", num, v*9/5+32), nil
	case 'F':
		return fmt.Sprintf("%s°F = %.1f°C", num, (v-32)*5/9), nil
	}
	return "", fmt.Errorf("unknown unit in %q, use C or F", s)
}
