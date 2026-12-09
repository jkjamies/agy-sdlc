package page

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const addressingDisclosurePrefix = "addr-"

type addressingRow struct {
	Kind          string
	Severity      string
	Where         string
	Summary       string
	Detail        string
	DisclosureKey string
}

func buildAddressingRows(scope string, items []task.ProgressItem) []addressingRow {
	if len(items) == 0 {
		return nil
	}
	rows := make([]addressingRow, 0, len(items))
	seen := make(map[string]int, len(items))
	for _, it := range items {
		detail := plain(it.Detail)
		var key string
		if strings.TrimSpace(detail) != "" {
			key = addressingDisclosureKey(scope, it, seen)
		} else {
			detail = ""
		}
		rows = append(rows, addressingRow{
			Kind:          it.Kind,
			Severity:      it.Severity,
			Where:         it.Where,
			Summary:       it.Summary,
			Detail:        detail,
			DisclosureKey: key,
		})
	}
	return rows
}

func addressingDisclosureKey(scope string, it task.ProgressItem, seen map[string]int) string {
	h := sha256.New()
	writeField := func(s string) {
		fmt.Fprintf(h, "%d:%s\x00", len(s), s)
	}
	writeField(strings.ToLower(strings.TrimSpace(scope)))
	writeField(it.Kind)
	writeField(it.Severity)
	writeField(it.Where)
	writeField(it.Summary)
	base := addressingDisclosurePrefix + hex.EncodeToString(h.Sum(nil)[:8])
	n := seen[base]
	seen[base] = n + 1
	if n == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, n+1)
}
