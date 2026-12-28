package tabplugin

import (
	"fmt"
	"strconv"
)

// FormatCost renders a USD cost compactly for indicator badges
// ($0.00, <$0.01, $1.23, $12.3, $123).
func FormatCost(cost float64) string {
	if cost <= 0 {
		return "$0.00"
	}
	if cost < 0.01 {
		return "<$0.01"
	}
	if cost < 10 {
		return fmt.Sprintf("$%.2f", cost)
	}
	if cost < 100 {
		return fmt.Sprintf("$%.1f", cost)
	}
	return fmt.Sprintf("$%.0f", cost)
}

// FormatTokens renders a token count compactly for indicator badges
// (123, 4.5k, 45k, 1.2M).
func FormatTokens(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	if n < 10_000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	if n < 1_000_000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
}
