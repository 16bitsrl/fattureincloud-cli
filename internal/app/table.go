package app

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Table prints rows on stdout. On a terminal: muted uppercase headers,
// right-aligned numeric columns (by index in rightAlign) and the widest
// column shrunk with an ellipsis to fit. In a pipe: TSV without headers.
func (a *App) Table(headers []string, rows [][]string, rightAlign ...int) {
	if !a.OutTTY {
		for _, row := range rows {
			cells := make([]string, len(row))
			for i, c := range row {
				cells[i] = escapeTSV(c)
			}
			fmt.Fprintln(a.Out, strings.Join(cells, "\t"))
		}
		return
	}
	right := map[int]bool{}
	for _, i := range rightAlign {
		right[i] = true
	}
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range rows {
		for i, c := range row {
			if i < len(widths) {
				if n := utf8.RuneCountInString(Sanitize(c)); n > widths[i] {
					widths[i] = n
				}
			}
		}
	}
	if max := a.TerminalWidth(); max > 0 {
		total := 0
		widest := 0
		for i, w := range widths {
			total += w + 2
			if w > widths[widest] {
				widest = i
			}
		}
		if over := total - 2 - max; over > 0 && widths[widest]-over >= 8 {
			widths[widest] -= over
		}
	}
	line := func(cells []string, header bool) {
		parts := make([]string, len(headers))
		for i := range headers {
			c := ""
			if i < len(cells) {
				c = Sanitize(cells[i])
			}
			c = truncate(c, widths[i])
			pad := strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c))
			if right[i] {
				c = pad + c
			} else if i < len(headers)-1 {
				c += pad
			}
			if header {
				c = a.Dim(c)
			}
			parts[i] = c
		}
		fmt.Fprintln(a.Out, strings.TrimRight(strings.Join(parts, "  "), " "))
	}
	upper := make([]string, len(headers))
	for i, h := range headers {
		upper[i] = strings.ToUpper(h)
	}
	line(upper, true)
	for _, row := range rows {
		line(row, false)
	}
}

func truncate(s string, w int) string {
	if utf8.RuneCountInString(s) <= w {
		return s
	}
	if w <= 1 {
		return "…"
	}
	r := []rune(s)
	return string(r[:w-1]) + "…"
}

func escapeTSV(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\t", "\\t")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return strings.ReplaceAll(s, "\r", "\\r")
}
