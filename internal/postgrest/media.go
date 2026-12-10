package postgrest

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

type ResponseFormat struct {
	MediaType             string
	ContentType           string
	CustomMediaTypes      []string
	CSV                   bool
	GeoJSON               bool
	GeoJSONGeometryColumn string
	Singular              bool
	StripNulls            bool
	Plan                  bool
	PlanFormat            string
	PlanFor               string
	PlanOptions           []string
	OpenAPI               bool
	Custom                bool
}

func Negotiate(h http.Header, root bool) (ResponseFormat, error) {
	rawAccept := h.Get("Accept")
	accepts := parseAccept(rawAccept)
	if len(accepts) == 0 && strings.TrimSpace(rawAccept) == "" {
		accepts = []acceptSpec{{Value: "*/*", Q: 1}}
	}
	var custom *ResponseFormat
	var customMediaTypes []string
	for _, accept := range accepts {
		format, ok := decodeAccept(accept.Value, root)
		base, _ := parseMediaParams(strings.ToLower(strings.TrimSpace(accept.Value)))
		if ok && !format.Custom {
			if custom != nil && (base == "*/*" || strings.HasSuffix(base, "/*")) {
				format.CustomMediaTypes = customMediaTypes
				return format, nil
			}
			return format, nil
		}
		if ok && custom == nil {
			saved := format
			custom = &saved
		}
		if ok && format.Custom {
			customMediaTypes = append(customMediaTypes, format.MediaType)
		}
	}
	if custom != nil {
		custom.CustomMediaTypes = customMediaTypes
		return *custom, nil
	}
	return ResponseFormat{}, MediaTypeError(h.Get("Accept"))
}

func AcceptsWildcard(h http.Header) bool {
	for _, accept := range parseAccept(h.Get("Accept")) {
		base, _ := parseMediaParams(strings.ToLower(strings.TrimSpace(accept.Value)))
		if base == "*/*" {
			return true
		}
	}
	return false
}

type acceptSpec struct {
	Value string
	Q     float64
	Pos   int
}

func parseAccept(raw string) []acceptSpec {
	var specs []acceptSpec
	for i, part := range splitTopLevel(raw, ',') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		q := 1.0
		pieces := splitTopLevel(part, ';')
		for _, piece := range pieces[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(piece), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				}
			}
		}
		if q <= 0 {
			continue
		}
		specs = append(specs, acceptSpec{Value: part, Q: q, Pos: i})
	}
	sort.SliceStable(specs, func(i, j int) bool {
		if specs[i].Q == specs[j].Q {
			return specs[i].Pos < specs[j].Pos
		}
		return specs[i].Q > specs[j].Q
	})
	return specs
}

func decodeAccept(raw string, root bool) (ResponseFormat, bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	base, params := parseMediaParams(lower)
	switch base {
	case "", "*/*", "application/json", "application/vnd.pgrst.array+json", "application/vnd.pgrst.array":
		return ResponseFormat{MediaType: "application/json", ContentType: "application/json; charset=utf-8"}, true
	case "application/openapi+json":
		if root {
			return ResponseFormat{MediaType: "application/openapi+json", ContentType: "application/openapi+json; charset=utf-8", OpenAPI: true}, true
		}
		return ResponseFormat{}, false
	case "text/csv":
		return ResponseFormat{MediaType: "text/csv", ContentType: "text/csv; charset=utf-8", CSV: true}, true
	case "application/geo+json":
		return ResponseFormat{MediaType: "application/geo+json", ContentType: "application/geo+json; charset=utf-8", GeoJSON: true}, true
	case "application/vnd.pgrst.object+json", "application/vnd.pgrst.object":
		return ResponseFormat{
			MediaType:   "application/vnd.pgrst.object+json",
			ContentType: contentType("application/vnd.pgrst.object+json", params),
			Singular:    true,
			StripNulls:  params["nulls"] == "stripped",
		}, true
	case "application/vnd.pgrst.array+json;nulls=stripped", "application/vnd.pgrst.array;nulls=stripped":
		return ResponseFormat{MediaType: "application/json", ContentType: "application/vnd.pgrst.array+json;nulls=stripped; charset=utf-8", StripNulls: true}, true
	case "application/vnd.pgrst.plan", "application/vnd.pgrst.plan+text", "application/vnd.pgrst.plan+json":
		planFormat := "text"
		planMedia := "application/vnd.pgrst.plan+text"
		if base == "application/vnd.pgrst.plan+json" {
			planFormat = "json"
			planMedia = "application/vnd.pgrst.plan+json"
		}
		forMedia := strings.Trim(params["for"], `"`)
		if forMedia == "" {
			forMedia = "application/json"
		}
		forMedia = canonicalPlanForMedia(forMedia)
		var opts []string
		if rawOpts := params["options"]; rawOpts != "" {
			for _, opt := range strings.Split(rawOpts, "|") {
				opt = strings.TrimSpace(opt)
				if opt != "" {
					opts = append(opts, opt)
				}
			}
		}
		ct := planContentType(planMedia, forMedia, opts)
		return ResponseFormat{MediaType: planMedia, ContentType: ct, Plan: true, PlanFormat: planFormat, PlanFor: forMedia, PlanOptions: opts}, true
	default:
		if strings.HasSuffix(base, "/*") {
			prefix := strings.TrimSuffix(base, "/*")
			if prefix == "application" {
				return ResponseFormat{MediaType: "application/json", ContentType: "application/json; charset=utf-8"}, true
			}
			if prefix == "text" {
				return ResponseFormat{MediaType: "text/csv", ContentType: "text/csv; charset=utf-8", CSV: true}, true
			}
		}
		if !root && validMediaType(base) {
			return ResponseFormat{MediaType: base, ContentType: contentTypeForMedia(base), Custom: true}, true
		}
		return ResponseFormat{}, false
	}
}

func canonicalPlanForMedia(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "application/vnd.pgrst.object":
		return "application/vnd.pgrst.object+json"
	default:
		return mediaType
	}
}

func planContentType(mediaType, forMedia string, opts []string) string {
	var b strings.Builder
	b.WriteString(mediaType)
	b.WriteString(`; for="`)
	b.WriteString(forMedia)
	b.WriteString(`"`)
	if len(opts) > 0 {
		b.WriteString("; options=")
		b.WriteString(strings.Join(opts, "|"))
	}
	b.WriteString("; charset=utf-8")
	return b.String()
}

func parseMediaParams(raw string) (string, map[string]string) {
	parts := splitTopLevel(raw, ';')
	base := strings.TrimSpace(parts[0])
	params := map[string]string{}
	for _, part := range parts[1:] {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		params[strings.ToLower(strings.TrimSpace(key))] = strings.Trim(strings.TrimSpace(value), `"`)
	}
	if (base == "application/vnd.pgrst.array+json" || base == "application/vnd.pgrst.array") && params["nulls"] == "stripped" {
		return base + ";nulls=stripped", params
	}
	return base, params
}

func contentType(base string, params map[string]string) string {
	if params["nulls"] == "stripped" {
		return base + ";nulls=stripped; charset=utf-8"
	}
	return base + "; charset=utf-8"
}

func validMediaType(mediaType string) bool {
	main, sub, ok := strings.Cut(mediaType, "/")
	if !ok || main == "" || sub == "" || strings.ContainsAny(mediaType, " \t\r\n") {
		return false
	}
	return true
}

func contentTypeForMedia(mediaType string) string {
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch mediaType {
	case "application/octet-stream":
		return mediaType
	case "application/json", "application/geo+json", "text/csv", "text/plain", "text/xml":
		return mediaType + "; charset=utf-8"
	default:
		return mediaType
	}
}

func MediaTypeError(rawAccept string) error {
	return &Error{
		Status:  http.StatusNotAcceptable,
		Code:    "PGRST107",
		Message: "None of these media types are available: " + rawAccept,
	}
}

func ResolveCustomMedia(format ResponseFormat, handler MediaHandler) ResponseFormat {
	if handler.ResolvedType != "" {
		format.MediaType = handler.ResolvedType
		format.ContentType = contentTypeForMedia(handler.ResolvedType)
	}
	format.Custom = true
	return format
}

func CustomMediaCandidates(format ResponseFormat) []string {
	seen := map[string]bool{}
	var out []string
	add := func(media string) {
		media = strings.ToLower(strings.TrimSpace(media))
		if media == "" || seen[media] {
			return
		}
		seen[media] = true
		out = append(out, media)
	}
	add(format.MediaType)
	for _, media := range format.CustomMediaTypes {
		add(media)
	}
	return out
}

func CanOverrideBuiltinMedia(mediaType string) bool {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "application/json", "application/geo+json", "text/csv":
		return true
	default:
		return false
	}
}

func CustomMediaSelectAllowed(handler MediaHandler, selectRaw string) bool {
	return handler.AnyElement || strings.TrimSpace(selectRaw) == ""
}

func FormatBody(raw []byte, format ResponseFormat, selectRaw string) ([]byte, error) {
	if format.Plan || format.Custom {
		if strings.EqualFold(format.MediaType, "pg/outfunc") {
			return normalizePGOutfuncJSONKeySpacing(raw), nil
		}
		return raw, nil
	}
	body := raw
	if len(body) == 0 {
		body = []byte("[]")
	}
	if format.StripNulls {
		stripped, err := StripNulls(body)
		if err != nil {
			return nil, err
		}
		body = stripped
	}
	if format.Singular {
		return SingularJSON(body)
	}
	if format.CSV {
		return JSONToCSV(body, selectRaw)
	}
	if format.GeoJSON {
		return JSONToGeoJSON(body, format.GeoJSONGeometryColumn)
	}
	return body, nil
}

func normalizePGOutfuncJSONKeySpacing(raw []byte) []byte {
	needle := []byte(`"":`)
	if !bytes.Contains(raw, needle) {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if i+len(needle) <= len(raw) && bytes.Equal(raw[i:i+len(needle)], needle) {
			out = append(out, `"": `...)
			i += len(needle)
			for i < len(raw) && raw[i] == ' ' {
				i++
			}
			i--
			continue
		}
		out = append(out, raw[i])
	}
	return out
}

func ResolveGeoJSON(format ResponseFormat, cache *SchemaCache, schema, relation, selectRaw string) (ResponseFormat, error) {
	if !format.GeoJSON {
		return format, nil
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return format, GeometryColumnMissingError()
	}
	column := geoJSONGeometryOutputColumn(table, selectRaw)
	if column == "" {
		return format, GeometryColumnMissingError()
	}
	format.GeoJSONGeometryColumn = column
	return format, nil
}

func ResolveGeoJSONForRoutine(format ResponseFormat, cache *SchemaCache, schema, routine, selectRaw string) ResponseFormat {
	if !format.GeoJSON || cache == nil {
		return format
	}
	routineMeta, ok := cache.FindRoutine(schema, routine)
	if !ok || routineMeta.ReturnType == "" || routineMeta.ReturnTypeSchema == "" {
		return format
	}
	table, ok := cache.Table(routineMeta.ReturnTypeSchema, routineMeta.ReturnType)
	if !ok {
		return format
	}
	column := geoJSONGeometryOutputColumn(table, selectRaw)
	if column != "" {
		format.GeoJSONGeometryColumn = column
	}
	return format
}

func geoJSONGeometryOutputColumn(table Table, selectRaw string) string {
	geometryColumns := map[string]bool{}
	var firstGeometry string
	for _, col := range table.Columns {
		if IsGeometryColumn(col) {
			geometryColumns[col.Name] = true
			if firstGeometry == "" {
				firstGeometry = col.Name
			}
		}
	}
	if firstGeometry == "" {
		return ""
	}
	if strings.TrimSpace(selectRaw) == "" {
		return firstGeometry
	}
	for _, item := range splitTopLevel(selectRaw, ',') {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if item == "*" {
			return firstGeometry
		}
		alias, expr := selectAliasAndExpression(item)
		base := selectBaseColumn(expr)
		if geometryColumns[base] {
			if alias != "" {
				return alias
			}
			return base
		}
	}
	return ""
}

func selectAliasAndExpression(item string) (string, string) {
	if idx := strings.Index(item, ":"); idx > 0 {
		alias := strings.TrimSpace(item[:idx])
		expr := strings.TrimSpace(item[idx+1:])
		if alias != "" && expr != "" {
			return alias, expr
		}
	}
	return "", item
}

func selectBaseColumn(expr string) string {
	expr = strings.TrimSpace(expr)
	for _, sep := range []string{"->>", "->", "::", "."} {
		if idx := strings.Index(expr, sep); idx >= 0 {
			expr = expr[:idx]
		}
	}
	return strings.Trim(strings.TrimSpace(expr), `"`)
}

func IsGeometryColumn(col Column) bool {
	return strings.EqualFold(col.UDTName, "geometry") ||
		strings.EqualFold(col.Type, "geometry") ||
		strings.HasSuffix(strings.ToLower(col.Type), ".geometry")
}

func GeometryColumnMissingError() error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "22023",
		Message: "geometry column is missing",
	}
}

func JSONToGeoJSON(raw []byte, geometryColumn string) ([]byte, error) {
	if geometryColumn == "" {
		return nil, GeometryColumnMissingError()
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		var single map[string]any
		if singleErr := json.Unmarshal(raw, &single); singleErr != nil {
			return nil, err
		}
		if len(single) > 0 {
			rows = []map[string]any{single}
		}
	}
	features := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		geometry, ok := row[geometryColumn]
		if !ok {
			return nil, GeometryColumnMissingError()
		}
		properties := make(map[string]any, len(row))
		for key, value := range row {
			if key == geometryColumn {
				continue
			}
			properties[key] = value
		}
		features = append(features, map[string]any{
			"type":       "Feature",
			"geometry":   stripGeoJSONCRS(geometry),
			"properties": properties,
		})
	}
	return json.Marshal(map[string]any{
		"type":     "FeatureCollection",
		"features": features,
	})
}

func stripGeoJSONCRS(value any) any {
	object, ok := value.(map[string]any)
	if !ok {
		return value
	}
	out := make(map[string]any, len(object))
	for key, val := range object {
		if key == "crs" {
			continue
		}
		if key == "coordinates" {
			out[key] = roundGeoJSONCoordinates(val)
			continue
		}
		out[key] = normalizeGeoJSONGeometry(val)
	}
	return out
}

func normalizeGeoJSONGeometry(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return stripGeoJSONCRS(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalizeGeoJSONGeometry(item)
		}
		return out
	default:
		return value
	}
}

func roundGeoJSONCoordinates(value any) any {
	switch v := value.(type) {
	case float64:
		rounded := math.Round(v*1e9) / 1e9
		if rounded == 0 {
			return float64(0)
		}
		return rounded
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = roundGeoJSONCoordinates(item)
		}
		return out
	default:
		return value
	}
}

func SingularJSON(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] != '[' {
		return trimmed, nil
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(trimmed, &rows); err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, SingularRowsError(int64(len(rows)))
	}
	if len(rows[0]) == 0 {
		return []byte("null"), nil
	}
	return rows[0], nil
}

func SingularRowsError(rows int64) error {
	return &Error{
		Status:  http.StatusNotAcceptable,
		Code:    "PGRST116",
		Message: "Cannot coerce the result to a single JSON object",
		Details: fmt.Sprintf("The result contains %d rows", rows),
	}
}

func StripNulls(raw []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(stripNullValue(v))
}

func stripNullValue(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = stripNullValue(x[i])
		}
		return x
	case map[string]any:
		for key, value := range x {
			if value == nil {
				delete(x, key)
				continue
			}
			x[key] = stripNullValue(value)
		}
		return x
	default:
		return v
	}
}

func JSONToCSV(raw []byte, selectRaw string) ([]byte, error) {
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	cols := csvColumns(selectRaw, raw, rows)
	var b strings.Builder
	w := csv.NewWriter(&b)
	if err := w.Write(cols); err != nil {
		return nil, err
	}
	for _, row := range rows {
		record := make([]string, len(cols))
		for i, col := range cols {
			record[i] = csvValue(row[col])
		}
		if err := w.Write(record); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSuffix(b.String(), "\n")), nil
}

func csvColumns(selectRaw string, raw []byte, rows []map[string]any) []string {
	var cols []string
	if items, err := ParseSelectTree(selectRaw); err == nil {
		for _, item := range items {
			if !item.Embed && item.Name != "*" {
				cols = append(cols, item.outputName())
			}
		}
	}
	if len(cols) > 0 {
		return cols
	}
	if cols := firstJSONObjectColumns(raw); len(cols) > 0 {
		return cols
	}
	seen := map[string]bool{}
	for _, row := range rows {
		for key := range row {
			if !seen[key] {
				seen[key] = true
				cols = append(cols, key)
			}
		}
	}
	sort.Strings(cols)
	return cols
}

func firstJSONObjectColumns(raw []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		return nil
	}
	tok, err = dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil
	}
	var cols []string
	for dec.More() {
		tok, err = dec.Token()
		if err != nil {
			return nil
		}
		key, ok := tok.(string)
		if !ok {
			return nil
		}
		cols = append(cols, key)
		var skip any
		if err := dec.Decode(&skip); err != nil {
			return nil
		}
	}
	return cols
}

func csvValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}
