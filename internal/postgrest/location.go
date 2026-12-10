package postgrest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func LocationHeader(relation string, table Table, raw []byte) (string, bool, error) {
	if relation == "" || len(table.PrimaryKey) == 0 || len(raw) == 0 {
		return "", false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var rows []map[string]any
	if err := dec.Decode(&rows); err != nil {
		return "", false, err
	}
	if len(rows) != 1 {
		return "", false, nil
	}
	row := rows[0]
	parts := make([]string, 0, len(table.PrimaryKey))
	for _, pk := range table.PrimaryKey {
		value, ok := row[pk]
		if !ok {
			return "", false, nil
		}
		op := "eq." + locationValue(value)
		if value == nil {
			op = "is.null"
		}
		parts = append(parts, url.QueryEscape(pk)+"="+url.QueryEscape(op))
	}
	return "/" + url.PathEscape(relation) + "?" + strings.Join(parts, "&"), true, nil
}

func locationValue(value any) string {
	switch v := value.(type) {
	case json.Number:
		return v.String()
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}
