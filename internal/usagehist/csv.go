// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// csvHeader is fixed (design 096 H-5); a spreadsheet keys on it.
var csvHeader = []string{"day", "harness", "model", "workspace", "in_tokens", "out_tokens", "cache_read", "cache_write", "replies", "list_cost_usd", "cost_known"}

// cell keeps a spreadsheet from reading text as a formula: the rule of
// internal/actors/usage_csv.go csvCell.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// usd renders µUSD as dollars with six decimals, exactly.
func usd(micro int64) string {
	sign := ""
	if micro < 0 {
		sign, micro = "-", -micro
	}
	return fmt.Sprintf("%s%d.%06d", sign, micro/1_000_000, micro%1_000_000)
}

// WriteCSV writes rows under the fixed header. The workspace column is the
// basename only: the full path never leaves the machine (design 096 H-5).
func WriteCSV(w io.Writer, rows []Row) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeader); err != nil {
		return err
	}
	for _, r := range rows {
		ws := r.Workspace
		if ws != "" {
			ws = filepath.Base(ws)
		}
		rec := []string{cell(r.Day), cell(r.Harness), cell(r.Model), cell(ws),
			strconv.FormatInt(r.In, 10), strconv.FormatInt(r.Out, 10), strconv.FormatInt(r.CacheRead, 10),
			strconv.FormatInt(r.CacheWrite, 10), strconv.FormatInt(r.Replies, 10), usd(r.CostMicroUSD), strconv.FormatBool(r.CostKnown)}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteCSVFile writes the CSV to a new file, mode 0600. An existing file is
// never overwritten: the error wraps fs.ErrExist.
func WriteCSVFile(path string, rows []Row) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := WriteCSV(f, rows); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Group folds rows by "model" (harness and model), "workspace" or "day";
// the other key fields are left empty. A group is CostKnown only when every
// row in it is.
func Group(rows []Row, by string) ([]Row, error) {
	var keyOf func(Row) Row
	switch by {
	case "model":
		keyOf = func(r Row) Row { return Row{Harness: r.Harness, Model: r.Model} }
	case "workspace":
		keyOf = func(r Row) Row { return Row{Workspace: r.Workspace} }
	case "day":
		keyOf = func(r Row) Row { return Row{Day: r.Day} }
	default:
		return nil, fmt.Errorf("group by %q: want model, workspace or day", by)
	}
	groups := map[string]*Row{}
	for _, r := range rows {
		k := keyOf(r)
		id := k.Day + "\x00" + k.key()
		g := groups[id]
		if g == nil {
			k.CostKnown = true
			g = &k
			groups[id] = g
		}
		g.In += r.In
		g.Out += r.Out
		g.CacheRead += r.CacheRead
		g.CacheWrite += r.CacheWrite
		g.Replies += r.Replies
		g.CostMicroUSD += r.CostMicroUSD
		g.CostKnown = g.CostKnown && r.CostKnown
	}
	out := make([]Row, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].key() < out[j].key()
	})
	return out, nil
}
