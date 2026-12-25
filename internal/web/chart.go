package web

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"finance/internal/store"
)

// series is one line on a chart: a value per day.
type series []int64

// cumulative turns per-date changes into a daily running total from start to
// end (inclusive); the total before start is carried in.
func cumulative(changes []store.DayAmount, start, end time.Time) series {
	var total int64
	i := 0
	for ; i < len(changes) && changes[i].Date.Before(start); i++ {
		total += changes[i].Amount
	}
	var out series
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		for ; i < len(changes) && !changes[i].Date.After(d); i++ {
			total += changes[i].Amount
		}
		out = append(out, total)
	}
	return out
}

// sparkPath draws lines in a w×h box. All series share one scale; each may
// be shorter than days (a month still in progress). It returns one SVG path
// per series plus, for the first, a closed area under it.
func sparkPath(w, h float64, days int, lines ...series) (paths []template.HTMLAttr, area template.HTMLAttr) {
	if days < 2 {
		days = 2
	}
	lo, hi := int64(0), int64(0)
	first := true
	for _, l := range lines {
		for _, v := range l {
			if first || v < lo {
				lo = v
			}
			if first || v > hi {
				hi = v
			}
			first = false
		}
	}
	if hi == lo {
		hi = lo + 1
	}
	const pad = 3.0
	x := func(i int) float64 { return float64(i) * w / float64(days-1) }
	y := func(v int64) float64 { return pad + (h-2*pad)*(1-float64(v-lo)/float64(hi-lo)) }
	for n, l := range lines {
		var b strings.Builder
		step := 1
		if len(l) > 160 {
			step = len(l) / 160
		}
		for i := 0; i < len(l); i += step {
			if i == 0 {
				fmt.Fprintf(&b, "M%.1f %.1f", x(i), y(l[i]))
			} else {
				fmt.Fprintf(&b, " L%.1f %.1f", x(i), y(l[i]))
			}
		}
		if last := len(l) - 1; last > 0 && last%step != 0 {
			fmt.Fprintf(&b, " L%.1f %.1f", x(last), y(l[last]))
		}
		d := b.String()
		paths = append(paths, template.HTMLAttr(`d="`+d+`"`))
		if n == 0 && len(l) > 1 {
			area = template.HTMLAttr(fmt.Sprintf(`d="%s L%.1f %.1f L0 %.1f Z"`, d, x(len(l)-1), h, h))
		}
	}
	return paths, area
}
