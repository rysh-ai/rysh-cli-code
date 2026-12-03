// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strconv"
	"strings"
)

// parseCPUTime reads ps's cumulative CPU time ("[[dd-]hh:]mm:ss[.cc]") in
// seconds; "" or junk is 0.
func parseCPUTime(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	days := 0.0
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0
		}
		days, s = float64(n), rest
	}
	total := 0.0
	for _, part := range strings.Split(s, ":") {
		v, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0
		}
		total = total*60 + v
	}
	return days*86400 + total
}
