package tools

import (
	"fmt"
	"strings"
)

// The "Sorted by" header of the long-window scan table. Rows without the sort key already
// follow the rows that have it (sortOpportunities), but a table in which few or no rows have
// the key must not read as a ranking: a model reads rank 1 as "best". The line says how many
// rows have the key and, when none does, says so, names the column that has data and leaves
// the order as it is (by current |APR|): it never re-sorts by another key.

// longSortFigure reports whether the row has the figure a long-window sort ranks on (win
// indexes longWindows; combined = funding + earn, else funding).
func longSortFigure(r opportunityRow, win int, combined bool) bool {
	if combined {
		return r.lw[win].combined != nil
	}
	return r.lw[win].apr != nil
}

// longSortKey is the sort_by value that ranks on window win.
func longSortKey(win int, combined bool) string {
	if combined {
		return "combined_apy_" + strings.ToLower(longWindows[win].label)
	}
	return "apr_" + strings.ToLower(longWindows[win].label)
}

// longSortLine renders the header line (with its blank line after) for the displayed rows.
func longSortLine(display []opportunityRow, sortBy, sortOrder string, earnErrs []string) string {
	win, combined, _ := longSortSpec(sortBy)
	n := 0
	for _, r := range display {
		if longSortFigure(r, win, combined) {
			n++
		}
	}
	line := fmt.Sprintf("Sorted by: %s %s", sortBy, sortOrder)
	switch {
	case n == len(display):
	case n > 0:
		line += fmt.Sprintf(" (%d of %d rows have it; the rest follow, unranked)", n, len(display))
	default:
		kind := "APR"
		if combined {
			kind = "combined"
		}
		line = fmt.Sprintf("NOT ranked by %s: no row has a %s %s figure, so rows are in current-|APR| order.", sortBy, longWindows[win].label, kind)
		line += " " + longSortAlternative(display, win, combined)
	}
	if combined && len(earnErrs) > 0 {
		var ex []string
		for _, e := range earnErrs {
			name, _, _ := strings.Cut(e, ":")
			ex = append(ex, strings.TrimSuffix(strings.TrimSpace(name), " products"))
		}
		line += fmt.Sprintf(" Earn data failed for %s: its rows have no Comb figure.", strings.Join(ex, ", "))
	}
	return line + "\n\n"
}

// longSortAlternative names the nearest column that has data: the other window of the same
// kind, then the funding column of the same window, then the other window's funding column.
func longSortAlternative(display []opportunityRow, win int, combined bool) string {
	other := 1 - win
	for _, c := range []struct {
		win      int
		combined bool
		label    string
	}{
		{other, combined, longWindows[other].label + map[bool]string{true: " combined", false: " APR"}[combined]},
		{win, false, longWindows[win].label + " APR"},
		{other, false, longWindows[other].label + " APR"},
	} {
		if c.win == win && c.combined == combined {
			continue
		}
		for _, r := range display {
			if longSortFigure(r, c.win, c.combined) {
				return fmt.Sprintf("%s has data: sort_by=%s.", c.label, longSortKey(c.win, c.combined))
			}
		}
	}
	return "No 3M or 6M figure has data."
}
