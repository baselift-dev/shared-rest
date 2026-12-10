package postgrest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/bits"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/verdent/shared-rest/internal/compat"
	"github.com/verdent/shared-rest/internal/db"
)

type SchemaCache struct {
	CompatProfile        compat.Profile
	Schema               string
	SchemaDescription    string
	Tables               map[string]Table
	LegacyTables         map[string]Table
	Relationships        map[string][]Relationship
	MediaHandlers        map[string]MediaHandler
	Representations      map[string]DataRepresentation
	Routines             []Routine
	LoadedAt             time.Time
	OpenAPIVisibilitySet bool
}

type Table struct {
	OID            int64    `json:"-"`
	Schema         string   `json:"schema"`
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Description    string   `json:"description,omitempty"`
	Columns        []Column `json:"columns"`
	PrimaryKey     []string `json:"primary_key,omitempty"`
	Insertable     bool     `json:"insertable"`
	Updatable      bool     `json:"updatable"`
	Deletable      bool     `json:"deletable"`
	OpenAPIVisible bool     `json:"-"`
}

type Column struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	NominalType string   `json:"nominal_type,omitempty"`
	UDTSchema   string   `json:"udt_schema,omitempty"`
	UDTName     string   `json:"udt_name,omitempty"`
	BaseSchema  string   `json:"base_schema,omitempty"`
	BaseType    string   `json:"base_type,omitempty"`
	Nullable    bool     `json:"nullable"`
	Default     string   `json:"default,omitempty"`
	MaxLength   *int     `json:"max_length,omitempty"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

type Relationship struct {
	Constraint     string    `json:"constraint"`
	SourceSchema   string    `json:"source_schema"`
	SourceTable    string    `json:"source_table"`
	TargetSchema   string    `json:"target_schema"`
	TargetTable    string    `json:"target_table"`
	SourceColumns  []string  `json:"source_columns"`
	TargetColumns  []string  `json:"target_columns"`
	ToOne          bool      `json:"to_one"`
	OneToOne       bool      `json:"one_to_one,omitempty"`
	Junction       *Junction `json:"junction,omitempty"`
	Computed       bool      `json:"computed,omitempty"`
	Inverse        bool      `json:"-"`
	FunctionSchema string    `json:"function_schema,omitempty"`
	FunctionName   string    `json:"function_name,omitempty"`
}

type Junction struct {
	Schema           string   `json:"schema"`
	Table            string   `json:"table"`
	SourceConstraint string   `json:"source_constraint,omitempty"`
	TargetConstraint string   `json:"target_constraint,omitempty"`
	SourceColumns    []string `json:"source_columns"`
	TargetColumns    []string `json:"target_columns"`
	SourceFKCols     []string `json:"source_fk_columns"`
	TargetFKCols     []string `json:"target_fk_columns"`
}

type Routine struct {
	OID              int64             `json:"-"`
	Schema           string            `json:"schema"`
	Name             string            `json:"name"`
	Description      string            `json:"description,omitempty"`
	Volatility       string            `json:"volatility"`
	ReturnsSet       bool              `json:"returns_set"`
	ReturnType       string            `json:"return_type"`
	ReturnTypeSchema string            `json:"return_type_schema,omitempty"`
	ReturnBaseType   string            `json:"return_base_type,omitempty"`
	ReturnBaseSchema string            `json:"return_base_schema,omitempty"`
	Params           []RoutineParam    `json:"params,omitempty"`
	OutParams        []RoutineParam    `json:"out_params,omitempty"`
	FunctionSettings map[string]string `json:"function_settings,omitempty"`
	IsolationLevel   string            `json:"isolation_level,omitempty"`
	OpenAPIVisible   bool              `json:"-"`
}

type RoutineParam struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Variadic bool   `json:"variadic"`
}

type MediaHandler struct {
	Schema        string `json:"schema"`
	Name          string `json:"name"`
	TargetSchema  string `json:"target_schema"`
	TargetName    string `json:"target_name"`
	MediaType     string `json:"media_type"`
	ResolvedType  string `json:"resolved_type"`
	MediaSchema   string `json:"media_schema"`
	MediaTypeName string `json:"media_type_name"`
	AnyElement    bool   `json:"any_element"`
	Scalar        bool   `json:"scalar,omitempty"`
}

type DataRepresentation struct {
	SourceType string `json:"source_type"`
	TargetType string `json:"target_type"`
	Function   string `json:"function"`
}

func NewSchemaCache(schema string) *SchemaCache {
	return &SchemaCache{
		CompatProfile:   compat.V15,
		Schema:          schema,
		Tables:          map[string]Table{},
		LegacyTables:    map[string]Table{},
		Relationships:   map[string][]Relationship{},
		MediaHandlers:   map[string]MediaHandler{},
		Representations: map[string]DataRepresentation{},
		LoadedAt:        time.Now(),
	}
}

func (c *SchemaCache) SetCompatProfile(profile compat.Profile) {
	if c != nil {
		c.CompatProfile = compat.Effective(profile)
	}
}

func LoadSchemaCache(ctx context.Context, tx db.Tx, schemas []string) (*SchemaCache, error) {
	return LoadSchemaCacheWithExtraSearchPath(ctx, tx, schemas, nil)
}

func LoadSchemaCacheWithExtraSearchPath(ctx context.Context, tx db.Tx, schemas, extraSearchPath []string) (*SchemaCache, error) {
	if len(schemas) == 0 {
		return nil, BadRequestf("no exposed schemas configured")
	}
	cache := NewSchemaCache(schemas[0])
	if err := loadSchemaDescription(ctx, tx, schemas[0], cache); err != nil {
		return nil, err
	}
	if err := loadTables(ctx, tx, schemas, cache); err != nil {
		return nil, err
	}
	if err := loadRelationships(ctx, tx, schemas, cache); err != nil {
		return nil, err
	}
	if err := loadViewKeyDependencies(ctx, tx, schemas, appendUniqueStrings(schemas, extraSearchPath), cache); err != nil {
		return nil, err
	}
	if err := loadRoutines(ctx, tx, schemas, cache); err != nil {
		return nil, err
	}
	if err := loadComputedRelationships(ctx, tx, schemas, cache); err != nil {
		return nil, err
	}
	if err := loadDataRepresentations(ctx, tx, cache); err != nil {
		return nil, err
	}
	if err := loadMediaHandlers(ctx, tx, schemas, cache); err != nil {
		return nil, err
	}
	addManyToMany(cache)
	return cache, nil
}

func appendUniqueStrings(primary, extra []string) []string {
	out := make([]string, 0, len(primary)+len(extra))
	seen := map[string]bool{}
	for _, value := range append(append([]string{}, primary...), extra...) {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func loadSchemaDescription(ctx context.Context, tx db.Tx, schema string, cache *SchemaCache) error {
	var description sql.NullString
	if err := tx.QueryRow(ctx, `select pg_catalog.obj_description($1::regnamespace, 'pg_namespace')`, schema).Scan(&description); err != nil {
		return err
	}
	if description.Valid {
		cache.SchemaDescription = description.String
	}
	return nil
}

func (c *SchemaCache) Table(schema, name string) (Table, bool) {
	if c == nil {
		return Table{}, false
	}
	table, ok := c.Tables[cacheKey(schema, name)]
	if !ok && c.CompatProfile.IsV12() {
		table, ok = c.LegacyTables[cacheKey(schema, name)]
	}
	return table, ok
}

func (c *SchemaCache) isLegacyTable(schema, name string) bool {
	if c == nil {
		return false
	}
	_, ok := c.LegacyTables[cacheKey(schema, name)]
	return ok
}

func (c *SchemaCache) TableNotFound(schema, relation string) error {
	if c != nil && c.CompatProfile.IsV12() {
		return &Error{
			Status:  http.StatusNotFound,
			Code:    "42P01",
			Message: fmt.Sprintf("relation \"%s.%s\" does not exist", schema, relation),
		}
	}
	if c == nil {
		return TableNotFound(schema, relation)
	}
	if hint := c.similarTableHint(schema, relation); hint != "" {
		return TableNotFoundHint(schema, relation, hint)
	}
	return TableNotFound(schema, relation)
}

func (c *SchemaCache) Representation(sourceType, targetType string) (DataRepresentation, bool) {
	if c == nil {
		return DataRepresentation{}, false
	}
	rep, ok := c.Representations[representationKey(sourceType, targetType)]
	return rep, ok
}

func representationKey(sourceType, targetType string) string {
	return strings.TrimSpace(sourceType) + "|" + strings.TrimSpace(targetType)
}

func (c *SchemaCache) similarTableHint(schema, relation string) string {
	bestName := ""
	bestScore := 0.0
	for _, table := range c.Tables {
		if table.Schema != schema {
			continue
		}
		score := identifierSimilarity(relation, table.Name)
		if score > bestScore || (score == bestScore && table.Name < bestName) {
			bestScore = score
			bestName = table.Name
		}
	}
	if bestScore < 0.75 || bestName == "" {
		return ""
	}
	return fmt.Sprintf("Perhaps you meant the table '%s.%s'", schema, bestName)
}

func identifierSimilarity(a, b string) float64 {
	ar := []rune(a)
	br := []rune(b)
	maxLen := len(ar)
	if len(br) > maxLen {
		maxLen = len(br)
	}
	if maxLen == 0 {
		return 1
	}
	dist := levenshteinRunes(ar, br)
	return float64(maxLen-dist) / float64(maxLen)
}

func levenshteinRunes(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, ar := range a {
		curr[0] = i + 1
		for j, br := range b {
			cost := 0
			if ar != br {
				cost = 1
			}
			curr[j+1] = minInt(curr[j]+1, prev[j+1]+1, prev[j]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func minInt(values ...int) int {
	if len(values) == 0 {
		return 0
	}
	out := values[0]
	for _, value := range values[1:] {
		if value < out {
			out = value
		}
	}
	return out
}

func (c *SchemaCache) FindRelationship(sourceSchema, sourceTable, token string) (Relationship, error) {
	name, hint, joinType := parseEmbedToken(token)
	_ = joinType
	rels := c.Relationships[cacheKey(sourceSchema, sourceTable)]
	var matches []Relationship
	for _, rel := range rels {
		if c.CompatProfile.IsV12() && (c.isLegacyTable(sourceSchema, sourceTable) || c.isLegacyTable(rel.TargetSchema, rel.TargetTable)) {
			continue
		}
		if rel.Computed {
			if rel.FunctionName != name && rel.Constraint != name {
				continue
			}
		} else {
			if _, ok := c.Table(rel.TargetSchema, rel.TargetTable); !ok {
				continue
			}
			if rel.TargetTable != name && rel.Constraint != name && !contains(rel.SourceColumns, name) {
				continue
			}
		}
		if hint != "" && !relationshipMatchesHint(rel, hint) {
			continue
		}
		matches = append(matches, rel)
	}
	if len(matches) == 0 {
		details := fmt.Sprintf("Searched for a foreign key relationship between '%s' and '%s' in the schema '%s', but no matches were found.", sourceTable, name, sourceSchema)
		if hint != "" {
			details = fmt.Sprintf("Searched for a foreign key relationship between '%s' and '%s' using the hint '%s' in the schema '%s', but no matches were found.", sourceTable, name, hint, sourceSchema)
		}
		err := &Error{
			Status:  http.StatusBadRequest,
			Code:    "PGRST200",
			Message: fmt.Sprintf("Could not find a relationship between '%s' and '%s' in the schema cache", sourceTable, name),
			Details: details,
		}
		if hint == "" {
			relHint := ""
			if c.CompatProfile.IsV12() && c.isLegacyTable(sourceSchema, sourceTable) {
				relHint = c.legacySourceRelationshipHint(sourceSchema, sourceTable, name)
			} else {
				relHint = c.similarRelationshipHint(sourceSchema, sourceTable, name)
			}
			if relHint != "" {
				err.Hint = relHint
			}
		}
		return Relationship{}, err
	}
	if len(matches) > 1 {
		if narrowed := narrowSelfRelationshipMatches(matches, sourceSchema, sourceTable, name, hint); len(narrowed) == 1 {
			matches = narrowed
		} else if narrowed := sameTargetAsSourceMatches(matches, sourceSchema, sourceTable); len(narrowed) == 1 {
			matches = narrowed
		}
	}
	if len(matches) > 1 && hint == "" {
		if narrowed := c.visibleTargetNameMatches(matches, name); len(narrowed) == 1 {
			matches = narrowed
		} else if narrowed := c.baseTargetConstraintOrColumnMatches(matches, name); len(narrowed) == 1 {
			matches = narrowed
		}
	}
	if len(matches) > 1 {
		sortAmbiguousRelationships(matches)
		return Relationship{}, &Error{
			Status:  http.StatusMultipleChoices,
			Code:    "PGRST201",
			Message: fmt.Sprintf("Could not embed because more than one relationship was found for '%s' and '%s'", sourceTable, name),
			Details: ambiguousRelationshipDetails(matches),
			Hint:    fmt.Sprintf("Try changing '%s' to one of the following: %s. Find the desired relationship in the 'details' key.", name, ambiguousRelationshipHint(matches)),
		}
	}
	return matches[0], nil
}

func (c *SchemaCache) legacySourceRelationshipHint(schema, sourceTable, targetName string) string {
	if strings.HasSuffix(sourceTable, "_default") && targetName != "" {
		return fmt.Sprintf("Perhaps you meant '%s' instead of '%s'.", targetName, sourceTable)
	}
	bestName := ""
	bestScore := 0.0
	for _, table := range c.Tables {
		if table.Schema != schema {
			continue
		}
		score := identifierSimilarity(sourceTable, table.Name)
		if strings.HasPrefix(sourceTable, table.Name+"_") {
			score = 1
		}
		if score > bestScore || (score == bestScore && (bestName == "" || table.Name < bestName)) {
			bestScore = score
			bestName = table.Name
		}
	}
	if bestScore < 0.55 || bestName == "" {
		return ""
	}
	return fmt.Sprintf("Perhaps you meant '%s' instead of '%s'.", bestName, sourceTable)
}

func sortAmbiguousRelationships(matches []Relationship) {
	sort.SliceStable(matches, func(i, j int) bool {
		return relationshipSortKey(matches[i]) < relationshipSortKey(matches[j])
	})
}

func relationshipSortKey(rel Relationship) string {
	return strings.Join([]string{
		rel.SourceSchema,
		rel.SourceTable,
		rel.TargetSchema,
		rel.TargetTable,
		strconv.Itoa(relationshipCardinalityRank(rel)),
		relationshipSortDetail(rel),
	}, "\x00")
}

func relationshipCardinalityRank(rel Relationship) int {
	switch {
	case rel.Junction != nil:
		return 3
	case rel.OneToOne:
		return 2
	case rel.ToOne:
		return 1
	default:
		return 0
	}
}

func relationshipSortDetail(rel Relationship) string {
	if rel.Junction != nil {
		return strings.Join([]string{
			rel.Junction.Schema,
			rel.Junction.Table,
			rel.Junction.SourceConstraint,
			strings.Join(rel.Junction.SourceColumns, "\x01"),
			strings.Join(rel.Junction.SourceFKCols, "\x01"),
			rel.Junction.TargetConstraint,
			strings.Join(rel.Junction.TargetColumns, "\x01"),
			strings.Join(rel.Junction.TargetFKCols, "\x01"),
		}, "\x00")
	}
	return strings.Join([]string{
		rel.Constraint,
		strings.Join(rel.SourceColumns, "\x01"),
		strings.Join(rel.TargetColumns, "\x01"),
	}, "\x00")
}

func ambiguousRelationshipDetails(matches []Relationship) []map[string]string {
	details := make([]map[string]string, 0, len(matches))
	for _, rel := range matches {
		details = append(details, map[string]string{
			"cardinality":  relationshipCardinality(rel),
			"relationship": relationshipDescription(rel),
			"embedding":    rel.SourceTable + " with " + rel.TargetTable,
		})
	}
	return details
}

func relationshipCardinality(rel Relationship) string {
	switch {
	case rel.Junction != nil:
		return "many-to-many"
	case rel.OneToOne:
		return "one-to-one"
	case rel.ToOne:
		return "many-to-one"
	default:
		return "one-to-many"
	}
}

func relationshipDescription(rel Relationship) string {
	if rel.Junction != nil {
		sourceConstraint := rel.Junction.SourceConstraint
		if sourceConstraint == "" {
			sourceConstraint = strings.Join(rel.Junction.SourceFKCols, ", ")
		}
		targetConstraint := rel.Junction.TargetConstraint
		if targetConstraint == "" {
			targetConstraint = strings.Join(rel.Junction.TargetFKCols, ", ")
		}
		return fmt.Sprintf("%s using %s%s and %s%s",
			rel.Junction.Table,
			sourceConstraint,
			formatColumnList(rel.Junction.SourceFKCols),
			targetConstraint,
			formatColumnList(rel.Junction.TargetFKCols),
		)
	}
	return fmt.Sprintf("%s using %s%s and %s%s",
		rel.Constraint,
		rel.SourceTable,
		formatColumnList(rel.SourceColumns),
		rel.TargetTable,
		formatColumnList(rel.TargetColumns),
	)
}

func formatColumnList(columns []string) string {
	return "(" + strings.Join(columns, ", ") + ")"
}

func ambiguousRelationshipHint(matches []Relationship) string {
	hints := make([]string, 0, len(matches))
	for _, rel := range matches {
		hint := rel.Constraint
		if rel.Junction != nil {
			hint = rel.Junction.Table
		}
		hints = append(hints, fmt.Sprintf("'%s!%s'", rel.TargetTable, hint))
	}
	return strings.Join(hints, ", ")
}

func relationshipMatchesHint(rel Relationship, hint string) bool {
	if rel.Constraint == hint || contains(rel.SourceColumns, hint) || contains(rel.TargetColumns, hint) {
		return true
	}
	return rel.Junction != nil && rel.Junction.Table == hint
}

func narrowSelfRelationshipMatches(matches []Relationship, sourceSchema, sourceTable, name, hint string) []Relationship {
	var self []Relationship
	for _, rel := range matches {
		if rel.Computed || rel.Junction != nil {
			continue
		}
		if rel.SourceSchema == sourceSchema && rel.SourceTable == sourceTable && rel.TargetSchema == sourceSchema && rel.TargetTable == sourceTable {
			self = append(self, rel)
		}
	}
	if len(self) < 2 {
		return nil
	}
	if name == sourceTable {
		return filterRelationships(self, func(rel Relationship) bool {
			if !rel.Inverse {
				return false
			}
			return hint == "" || rel.Constraint == hint || contains(rel.TargetColumns, hint)
		})
	}
	return filterRelationships(self, func(rel Relationship) bool {
		if rel.Inverse {
			return false
		}
		if rel.Constraint == name || contains(rel.SourceColumns, name) {
			return true
		}
		return hint != "" && (rel.Constraint == hint || contains(rel.SourceColumns, hint))
	})
}

func filterRelationships(rels []Relationship, keep func(Relationship) bool) []Relationship {
	var out []Relationship
	for _, rel := range rels {
		if keep(rel) {
			out = append(out, rel)
		}
	}
	return out
}

func sameTargetAsSourceMatches(matches []Relationship, sourceSchema, sourceTable string) []Relationship {
	var out []Relationship
	for _, rel := range matches {
		if rel.Computed || rel.Junction != nil {
			continue
		}
		if rel.TargetSchema == sourceSchema && rel.TargetTable == sourceTable {
			out = append(out, rel)
		}
	}
	return out
}

func directTargetNameMatches(matches []Relationship, name string) []Relationship {
	var out []Relationship
	for _, rel := range matches {
		if rel.Computed || rel.Junction != nil {
			continue
		}
		if rel.TargetTable == name {
			out = append(out, rel)
		}
	}
	return out
}

func (c *SchemaCache) visibleTargetNameMatches(matches []Relationship, name string) []Relationship {
	var out []Relationship
	for _, rel := range matches {
		if rel.TargetTable != name {
			continue
		}
		if _, ok := c.Table(rel.TargetSchema, rel.TargetTable); !ok {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func (c *SchemaCache) similarRelationshipHint(sourceSchema, sourceTable, name string) string {
	bestName := ""
	bestScore := 0.0
	for _, rel := range c.Relationships[cacheKey(sourceSchema, sourceTable)] {
		if rel.Computed || rel.Junction != nil {
			continue
		}
		if _, ok := c.Table(rel.TargetSchema, rel.TargetTable); !ok {
			continue
		}
		score := identifierSimilarity(name, rel.TargetTable)
		if strings.HasPrefix(name, rel.TargetTable+"_") {
			score = 1
		}
		if score > bestScore || (score == bestScore && (bestName == "" || rel.TargetTable < bestName)) {
			bestScore = score
			bestName = rel.TargetTable
		}
	}
	if bestScore < 0.55 || bestName == "" {
		return ""
	}
	return fmt.Sprintf("Perhaps you meant '%s' instead of '%s'.", bestName, name)
}

func (c *SchemaCache) baseTargetConstraintOrColumnMatches(matches []Relationship, name string) []Relationship {
	var out []Relationship
	for _, rel := range matches {
		if rel.Computed {
			continue
		}
		if rel.Constraint != name && !contains(rel.SourceColumns, name) && !contains(rel.TargetColumns, name) {
			continue
		}
		target, ok := c.Table(rel.TargetSchema, rel.TargetTable)
		if !ok || !isBaseRelationKind(target.Type) {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func (c *SchemaCache) FindMediaHandler(schema, relation, mediaType string) (MediaHandler, bool) {
	if c == nil {
		return MediaHandler{}, false
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if handler, ok := c.FindMediaHandlerExact(schema, relation, mediaType); ok {
		return handler, true
	}
	if handler, ok := c.MediaHandlers[mediaHandlerKey(schema, relation, "*/*")]; ok {
		return handler, true
	}
	handler, ok := c.MediaHandlers[mediaHandlerKey("*", "*", mediaType)]
	if ok {
		return handler, true
	}
	handler, ok = c.MediaHandlers[mediaHandlerKey("*", "*", "*/*")]
	return handler, ok
}

func (c *SchemaCache) FindMediaHandlerExact(schema, relation, mediaType string) (MediaHandler, bool) {
	if c == nil {
		return MediaHandler{}, false
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if handler, ok := c.MediaHandlers[mediaHandlerKey(schema, relation, mediaType)]; ok {
		return handler, true
	}
	handler, ok := c.MediaHandlers[mediaHandlerKey("*", "*", mediaType)]
	return handler, ok
}

func (c *SchemaCache) FindRoutine(schema, name string) (Routine, bool) {
	if c == nil {
		return Routine{}, false
	}
	for _, routine := range c.Routines {
		if routine.Schema == schema && routine.Name == name {
			return routine, true
		}
	}
	return Routine{}, false
}

func (c *SchemaCache) FindRoutines(schema, name string) []Routine {
	if c == nil {
		return nil
	}
	var out []Routine
	for _, routine := range c.Routines {
		if routine.Schema == schema && routine.Name == name {
			out = append(out, routine)
			if c.CompatProfile.IsV12() && c.routineOIDCollidesWithTable(routine.OID) {
				out = append(out, routine)
			}
		}
	}
	return out
}

func (c *SchemaCache) routineOIDCollidesWithTable(oid int64) bool {
	if oid == 0 {
		return false
	}
	for _, table := range c.Tables {
		if table.OID == oid {
			return true
		}
	}
	for _, table := range c.LegacyTables {
		if table.OID == oid {
			return true
		}
	}
	return false
}

func (c *SchemaCache) FindComputedField(sourceSchema, sourceTable, name string) (Routine, bool) {
	if c == nil {
		return Routine{}, false
	}
	for _, routine := range c.Routines {
		if routine.Schema != sourceSchema || routine.Name != name || routine.ReturnsSet || len(routine.Params) != 1 {
			continue
		}
		if _, ok := c.Table(routine.ReturnTypeSchema, routine.ReturnType); ok {
			continue
		}
		if routineParamMatchesRelation(routine.Params[0].Type, sourceSchema, sourceTable) {
			return routine, true
		}
	}
	return Routine{}, false
}

func (c *SchemaCache) RoutineReturnRelation(routine Routine) (string, string, bool) {
	if c == nil {
		return "", "", false
	}
	if routine.ReturnTypeSchema != "" && routine.ReturnType != "" {
		if _, ok := c.Table(routine.ReturnTypeSchema, routine.ReturnType); ok {
			return routine.ReturnTypeSchema, routine.ReturnType, true
		}
	}
	if routine.ReturnBaseSchema != "" && routine.ReturnBaseType != "" {
		if _, ok := c.Table(routine.ReturnBaseSchema, routine.ReturnBaseType); ok {
			return routine.ReturnBaseSchema, routine.ReturnBaseType, true
		}
	}
	return "", "", false
}

func routineParamMatchesRelation(paramType, schema, table string) bool {
	paramType = strings.TrimSpace(strings.Trim(paramType, `"`))
	paramType = strings.ReplaceAll(paramType, `"`, "")
	return paramType == table ||
		paramType == schema+"."+table ||
		paramType == CatalogQualified(schema, table)
}

func (c *SchemaCache) OpenAPIJSON(schema string) ([]byte, error) {
	return c.OpenAPIJSONWithOptions(schema, OpenAPIOptions{})
}

type OpenAPIOptions struct {
	SecurityActive   bool
	ServerProxyURI   string
	FollowPrivileges bool
	DefaultHost      string
	DefaultScheme    string
}

func (c *SchemaCache) OpenAPIJSONWithOptions(schema string, opts OpenAPIOptions) ([]byte, error) {
	mediaTypes := []string{
		"application/json",
		"application/vnd.pgrst.object+json;nulls=stripped",
		"application/vnd.pgrst.object+json",
		"text/csv",
	}
	info := jsonObject{
		{key: "description", value: "This is a dynamic API generated by PostgREST"},
		{key: "title", value: "PostgREST API"},
		{key: "version", value: openAPIVersion(c.CompatProfile)},
	}
	if c.SchemaDescription != "" {
		title, description := openAPIInfoFromSchemaDescription(c.SchemaDescription)
		if title != "" {
			info = setJSONField(info, "title", title)
		}
		// Native PostgREST treats a title-only schema comment as an explicit
		// empty description rather than falling back to the generated text.
		info = setJSONField(info, "description", description)
	}

	basePath := "/"
	host := ""
	scheme := ""
	if opts.ServerProxyURI != "" {
		if parsed, err := url.Parse(opts.ServerProxyURI); err == nil {
			if parsed.Host != "" {
				host = openAPIHostWithDefaultPort(parsed)
			}
			if parsed.Scheme != "" {
				scheme = parsed.Scheme
			}
			if parsed.Path != "" {
				basePath = parsed.Path
			}
		}
	} else {
		host = opts.DefaultHost
		scheme = opts.DefaultScheme
	}

	tables := c.NativeOpenAPITables(schema, opts.FollowPrivileges)
	paths := jsonObject{{key: "/", value: openAPIRootPath()}}
	definitions := jsonObject{}
	for _, table := range tables {
		definitions = append(definitions, jsonField(table.Name, table.openAPISchemaValue(c.Relationships[cacheKey(table.Schema, table.Name)], c.Tables, c.CompatProfile)))
		paths = append(paths, jsonField("/"+table.Name, table.openAPIPathValue()))
	}
	for _, routine := range c.NativeOpenAPIRoutines(schema, opts.FollowPrivileges) {
		paths = append(paths, jsonField("/rpc/"+routine.Name, routine.OpenAPIPath()))
	}

	spec := jsonObject{
		{key: "swagger", value: "2.0"},
		{key: "info", value: info},
	}
	if host != "" {
		spec = append(spec, jsonField("host", host))
	}
	spec = append(spec, jsonField("basePath", basePath))
	if scheme != "" {
		spec = append(spec, jsonField("schemes", []string{scheme}))
	}
	spec = append(spec,
		jsonField("consumes", mediaTypes),
		jsonField("produces", mediaTypes),
		jsonField("paths", paths),
		jsonField("definitions", definitions),
		jsonField("parameters", openAPIParameterDefinitions(tables, c.CompatProfile)),
		jsonField("externalDocs", jsonObject{
			{key: "description", value: "PostgREST Documentation"},
			{key: "url", value: openAPIDocsURL(c.CompatProfile)},
		}),
	)
	if opts.SecurityActive {
		spec = append(spec,
			jsonField("securityDefinitions", jsonObject{{
				key: "JWT",
				value: jsonObject{
					{key: "description", value: "Add the token prepending \"Bearer \" (without quotes) to it"},
					{key: "in", value: "header"},
					{key: "name", value: "Authorization"},
					{key: "type", value: "apiKey"},
				},
			}}),
			jsonField("security", []jsonObject{{{key: "JWT", value: []string{}}}}),
		)
	}
	return marshalJSONNoEscape(spec)
}

func openAPIVersion(profile compat.Profile) string {
	if profile.IsV12() {
		return "12.2.3"
	}
	return "15 (pre-release)"
}

func openAPIDocsURL(profile compat.Profile) string {
	if profile.IsV12() {
		return "https://postgrest.org/en/v12/references/api.html"
	}
	return "https://postgrest.org/en/latest/references/api.html"
}

type jsonFieldEntry struct {
	key   string
	value any
}

type jsonObject []jsonFieldEntry

func jsonField(key string, value any) jsonFieldEntry {
	return jsonFieldEntry{key: key, value: value}
}

func setJSONField(object jsonObject, key string, value any) jsonObject {
	for i := range object {
		if object[i].key == key {
			object[i].value = value
			return object
		}
	}
	return append(object, jsonField(key, value))
}

func (o jsonObject) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, field := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := marshalJSONStringNoEscape(field.key)
		if err != nil {
			return nil, err
		}
		value, err := marshalJSONNoEscape(field.value)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func marshalJSONStringNoEscape(value string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func marshalOpenAPISpec(spec map[string]any) ([]byte, error) {
	order := []string{
		"swagger",
		"info",
		"host",
		"basePath",
		"schemes",
		"consumes",
		"produces",
		"paths",
		"definitions",
		"parameters",
		"externalDocs",
		"securityDefinitions",
		"security",
	}
	seen := map[string]bool{}
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	writeKeyValue := func(key string) error {
		value, ok := spec[key]
		if !ok {
			return nil
		}
		encoded, err := marshalJSONNoEscape(value)
		if err != nil {
			return err
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		seen[key] = true
		keyJSON, _ := json.Marshal(key)
		buf.Write(keyJSON)
		buf.WriteByte(':')
		buf.Write(encoded)
		return nil
	}
	for _, key := range order {
		if err := writeKeyValue(key); err != nil {
			return nil, err
		}
	}
	var extras []string
	for key := range spec {
		if !seen[key] {
			extras = append(extras, key)
		}
	}
	sort.Strings(extras)
	for _, key := range extras {
		if err := writeKeyValue(key); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func openAPIInfoFromSchemaDescription(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if title, description, ok := strings.Cut(raw, "\n\n"); ok {
		return strings.TrimSpace(title), strings.TrimSpace(description)
	}
	lines := strings.SplitN(raw, "\n", 2)
	if len(lines) == 2 {
		return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	}
	return raw, ""
}

func openAPIHostWithDefaultPort(parsed *url.URL) string {
	if parsed == nil || parsed.Host == "" || parsed.Port() != "" {
		if parsed == nil {
			return ""
		}
		return parsed.Host
	}
	switch parsed.Scheme {
	case "http":
		return parsed.Host + ":80"
	case "https":
		return parsed.Host + ":443"
	default:
		return parsed.Host
	}
}

func (c *SchemaCache) SortedTables(schema string) []Table {
	out := make([]Table, 0, len(c.Tables)+len(c.LegacyTables))
	for _, table := range c.Tables {
		if table.Schema == schema {
			out = append(out, table)
		}
	}
	if c.CompatProfile.IsV12() {
		for _, table := range c.LegacyTables {
			if table.Schema == schema {
				out = append(out, table)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (c *SchemaCache) SortedOpenAPITables(schema string, followPrivileges bool) []Table {
	tables := c.SortedTables(schema)
	if !followPrivileges || !c.OpenAPIVisibilitySet {
		return tables
	}
	out := tables[:0]
	for _, table := range tables {
		if table.OpenAPIVisible {
			out = append(out, table)
		}
	}
	return out
}

func (c *SchemaCache) NativeOpenAPITables(schema string, followPrivileges bool) []Table {
	return nativeQualifiedIdentifierOrder(c.SortedOpenAPITables(schema, followPrivileges), func(table Table) (string, string) {
		return table.Schema, table.Name
	})
}

func (c *SchemaCache) SortedOpenAPIRoutines(schema string, followPrivileges bool) []Routine {
	out := make([]Routine, 0, len(c.Routines))
	for _, routine := range c.Routines {
		if routine.Schema != schema {
			continue
		}
		if routineComputedFieldCandidate(c, routine) {
			continue
		}
		if followPrivileges && c.OpenAPIVisibilitySet && !routine.OpenAPIVisible {
			continue
		}
		out = append(out, routine)
	}
	sort.Slice(out, func(i, j int) bool {
		return routineOpenAPILess(out[i], out[j])
	})
	return out
}

func (c *SchemaCache) NativeOpenAPIRoutines(schema string, followPrivileges bool) []Routine {
	groups := map[string][]Routine{}
	var keys []Routine
	for _, routine := range c.SortedOpenAPIRoutines(schema, followPrivileges) {
		key := cacheKey(routine.Schema, routine.Name)
		if _, ok := groups[key]; !ok {
			keys = append(keys, Routine{Schema: routine.Schema, Name: routine.Name})
		}
		groups[key] = append(groups[key], routine)
	}
	keys = nativeQualifiedIdentifierOrder(keys, func(routine Routine) (string, string) {
		return routine.Schema, routine.Name
	})
	out := make([]Routine, 0, len(keys))
	for _, keyRoutine := range keys {
		group := groups[cacheKey(keyRoutine.Schema, keyRoutine.Name)]
		sort.Slice(group, func(i, j int) bool {
			return routineOpenAPILess(group[i], group[j])
		})
		if len(group) > 0 {
			out = append(out, group[len(group)-1])
		}
	}
	return out
}

func routineOpenAPILess(a, b Routine) bool {
	if a.Schema == b.Schema && a.Name == b.Name && len(a.Params) != len(b.Params) {
		return len(a.Params) < len(b.Params)
	}
	if a.Schema != b.Schema {
		return a.Schema < b.Schema
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	if a.Description != b.Description {
		return a.Description < b.Description
	}
	for i := 0; i < len(a.Params) && i < len(b.Params); i++ {
		if cmp := compareRoutineParam(a.Params[i], b.Params[i]); cmp != 0 {
			return cmp < 0
		}
	}
	if len(a.Params) != len(b.Params) {
		return len(a.Params) < len(b.Params)
	}
	if a.ReturnType != b.ReturnType {
		return a.ReturnType < b.ReturnType
	}
	if a.Volatility != b.Volatility {
		return a.Volatility < b.Volatility
	}
	return a.ReturnsSet == false && b.ReturnsSet == true
}

func compareRoutineParam(a, b RoutineParam) int {
	if a.Name != b.Name {
		if a.Name < b.Name {
			return -1
		}
		return 1
	}
	if a.Type != b.Type {
		if a.Type < b.Type {
			return -1
		}
		return 1
	}
	if a.Required != b.Required {
		if !a.Required {
			return -1
		}
		return 1
	}
	if a.Variadic != b.Variadic {
		if !a.Variadic {
			return -1
		}
		return 1
	}
	return 0
}

type nativeHashEntry[T any] struct {
	hash  uint64
	key   string
	value T
}

type nativeHashNode[T any] struct {
	kind      nativeHashNodeKind
	hash      uint64
	key       string
	value     T
	bitmap    uint32
	children  []*nativeHashNode[T]
	collision []nativeHashEntry[T]
}

type nativeHashNodeKind int

const (
	nativeHashLeaf nativeHashNodeKind = iota
	nativeHashBitmap
	nativeHashCollision
)

func nativeQualifiedIdentifierOrder[T any](items []T, name func(T) (schema, identifier string)) []T {
	orderedInput := append([]T{}, items...)
	sort.SliceStable(orderedInput, func(i, j int) bool {
		si, ni := name(orderedInput[i])
		sj, nj := name(orderedInput[j])
		if si != sj {
			return si < sj
		}
		return ni < nj
	})

	var root *nativeHashNode[T]
	for _, item := range orderedInput {
		schema, identifier := name(item)
		entry := nativeHashEntry[T]{
			hash:  nativeQualifiedIdentifierHash(schema, identifier),
			key:   schema + "\x00" + identifier,
			value: item,
		}
		root = nativeHashInsert(root, entry, 0)
	}
	out := make([]T, 0, len(items))
	nativeHashTraverse(root, &out)
	return out
}

func nativeHashInsert[T any](node *nativeHashNode[T], entry nativeHashEntry[T], shift uint) *nativeHashNode[T] {
	if node == nil {
		return &nativeHashNode[T]{kind: nativeHashLeaf, hash: entry.hash, key: entry.key, value: entry.value}
	}
	switch node.kind {
	case nativeHashLeaf:
		if node.hash == entry.hash {
			if node.key == entry.key {
				return &nativeHashNode[T]{kind: nativeHashLeaf, hash: entry.hash, key: entry.key, value: entry.value}
			}
			return &nativeHashNode[T]{
				kind: nativeHashCollision,
				hash: entry.hash,
				collision: []nativeHashEntry[T]{
					{hash: node.hash, key: node.key, value: node.value},
					entry,
				},
			}
		}
		return nativeHashTwo(entry, node, shift)
	case nativeHashBitmap:
		m := nativeHashMask(entry.hash, shift)
		i := nativeHashSparseIndex(node.bitmap, m)
		children := append([]*nativeHashNode[T]{}, node.children...)
		if node.bitmap&m == 0 {
			children = append(children, nil)
			copy(children[i+1:], children[i:])
			children[i] = &nativeHashNode[T]{kind: nativeHashLeaf, hash: entry.hash, key: entry.key, value: entry.value}
			return &nativeHashNode[T]{kind: nativeHashBitmap, bitmap: node.bitmap | m, children: children}
		}
		children[i] = nativeHashInsert(children[i], entry, shift+5)
		return &nativeHashNode[T]{kind: nativeHashBitmap, bitmap: node.bitmap, children: children}
	case nativeHashCollision:
		if node.hash == entry.hash {
			collision := append([]nativeHashEntry[T]{}, node.collision...)
			for i := range collision {
				if collision[i].key == entry.key {
					collision[i] = entry
					return &nativeHashNode[T]{kind: nativeHashCollision, hash: node.hash, collision: collision}
				}
			}
			collision = append(collision, entry)
			return &nativeHashNode[T]{kind: nativeHashCollision, hash: node.hash, collision: collision}
		}
		wrapped := &nativeHashNode[T]{kind: nativeHashBitmap, bitmap: nativeHashMask(node.hash, shift), children: []*nativeHashNode[T]{node}}
		return nativeHashInsert(wrapped, entry, shift)
	default:
		return node
	}
}

func nativeHashTwo[T any](entry nativeHashEntry[T], existing *nativeHashNode[T], shift uint) *nativeHashNode[T] {
	bp1 := nativeHashMask(entry.hash, shift)
	bp2 := nativeHashMask(existing.hash, shift)
	if bp1 == bp2 {
		return &nativeHashNode[T]{kind: nativeHashBitmap, bitmap: bp1, children: []*nativeHashNode[T]{nativeHashTwo(entry, existing, shift+5)}}
	}
	leaf := &nativeHashNode[T]{kind: nativeHashLeaf, hash: entry.hash, key: entry.key, value: entry.value}
	children := []*nativeHashNode[T]{leaf, leaf}
	idx2 := 0
	if nativeHashIndex(entry.hash, shift) < nativeHashIndex(existing.hash, shift) {
		idx2 = 1
	}
	children[idx2] = existing
	return &nativeHashNode[T]{kind: nativeHashBitmap, bitmap: bp1 | bp2, children: children}
}

func nativeHashTraverse[T any](node *nativeHashNode[T], out *[]T) {
	if node == nil {
		return
	}
	switch node.kind {
	case nativeHashLeaf:
		*out = append(*out, node.value)
	case nativeHashBitmap:
		for _, child := range node.children {
			nativeHashTraverse(child, out)
		}
	case nativeHashCollision:
		for _, entry := range node.collision {
			*out = append(*out, entry.value)
		}
	}
}

func nativeHashMask(hash uint64, shift uint) uint32 {
	return uint32(1) << nativeHashIndex(hash, shift)
}

func nativeHashIndex(hash uint64, shift uint) uint {
	return uint((hash >> shift) & 31)
}

func nativeHashSparseIndex(bitmap, mask uint32) int {
	return bits.OnesCount32(bitmap & (mask - 1))
}

const nativeHashDefaultSalt uint64 = 14695981039346656037
const nativeHashFNVPrime uint64 = 1099511628211

func nativeQualifiedIdentifierHash(schema, name string) uint64 {
	return nativeHashText(nativeHashText(nativeHashDefaultSalt, schema), name)
}

func nativeHashText(salt uint64, value string) uint64 {
	data := []byte(value)
	hash := nativeHashInt(salt, uint64(len(data)))
	for _, b := range data {
		hash = (hash * nativeHashFNVPrime) ^ uint64(b)
	}
	return hash
}

func nativeHashInt(salt, value uint64) uint64 {
	hash := salt
	for _, shift := range []uint{48, 32, 16, 0} {
		hash = (hash * nativeHashFNVPrime) ^ ((value >> shift) & 0xffff)
	}
	return hash
}

func (t Table) OpenAPISchema(rels []Relationship, tables map[string]Table) map[string]any {
	properties := map[string]any{}
	var required []string
	for _, col := range t.Columns {
		pgType := openAPIColumnType(col)
		prop := openAPITypeSchema(pgType)
		prop["format"] = openAPIColumnFormat(col, pgType)
		if desc := openAPIColumnDescription(t, col, openAPIRelationshipForColumn(rels, col.Name, tables)); desc != "" {
			prop["description"] = desc
		}
		if def, ok := openAPIDefaultV12(pgType, col.Default); ok {
			prop["default"] = def
		}
		if col.MaxLength != nil {
			prop["maxLength"] = *col.MaxLength
		}
		if len(col.Enum) > 0 {
			prop["enum"] = col.Enum
		}
		properties[col.Name] = prop
		if !col.Nullable {
			required = append(required, col.Name)
		}
	}
	schema := map[string]any{"type": "object"}
	if len(properties) > 0 {
		schema["properties"] = properties
	}
	if t.Description != "" {
		schema["description"] = t.Description
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func (t Table) openAPISchemaValue(rels []Relationship, tables map[string]Table, profile compat.Profile) jsonObject {
	properties := jsonObject{}
	var required []string
	for _, col := range t.Columns {
		pgType := openAPIColumnType(col)
		prop := openAPITypeSchema(pgType)
		prop["format"] = openAPIColumnFormatForProfile(col, pgType, profile)
		if desc := openAPIColumnDescription(t, col, openAPIRelationshipForColumn(rels, col.Name, tables)); desc != "" {
			prop["description"] = desc
		}
		if def, ok := openAPIDefaultV12(pgType, col.Default); ok {
			prop["default"] = def
		}
		if col.MaxLength != nil {
			prop["maxLength"] = *col.MaxLength
		}
		if len(col.Enum) > 0 {
			prop["enum"] = col.Enum
		}
		properties = append(properties, jsonField(col.Name, prop))
		if !col.Nullable {
			required = append(required, col.Name)
		}
	}
	schema := jsonObject{}
	if t.Description != "" {
		schema = append(schema, jsonField("description", t.Description))
	}
	if len(required) > 0 {
		schema = append(schema, jsonField("required", required))
	}
	if len(properties) > 0 {
		schema = append(schema, jsonField("properties", properties))
	}
	schema = append(schema, jsonField("type", "object"))
	return schema
}

func openAPIRelationshipForColumn(rels []Relationship, column string, tables map[string]Table) Relationship {
	var best Relationship
	bestRank := 4
	for _, rel := range rels {
		if rel.Inverse || rel.Computed || !rel.ToOne || len(rel.SourceColumns) != 1 || len(rel.TargetColumns) != 1 || rel.SourceColumns[0] != column {
			continue
		}
		rank := openAPIRelationshipTargetRank(rel, tables)
		if rank < bestRank {
			best = rel
			bestRank = rank
		}
	}
	return best
}

func openAPIRelationshipTargetRank(rel Relationship, tables map[string]Table) int {
	table, ok := tables[cacheKey(rel.TargetSchema, rel.TargetTable)]
	if !ok {
		return 3
	}
	switch table.Type {
	case "BASE TABLE", "PARTITIONED TABLE", "FOREIGN TABLE", "LOCAL TEMPORARY":
		return 0
	case "VIEW", "MATERIALIZED VIEW":
		return 1
	default:
		return 2
	}
}

func (t Table) OpenAPIPath() map[string]any {
	summary, description := openAPISummaryDescription(t.Description)
	rowFilterRefs := make([]map[string]any, 0, len(t.Columns))
	for _, col := range t.Columns {
		rowFilterRefs = append(rowFilterRefs, openAPIParamRef("rowFilter."+t.Name+"."+col.Name))
	}
	itemArray := map[string]any{
		"type":  "array",
		"items": map[string]any{"$ref": "#/definitions/" + t.Name},
	}
	getParams := append([]map[string]any{}, rowFilterRefs...)
	getParams = append(getParams,
		openAPIParamRef("select"),
		openAPIParamRef("order"),
		openAPIParamRef("range"),
		openAPIParamRef("rangeUnit"),
		openAPIParamRef("offset"),
		openAPIParamRef("limit"),
		openAPIParamRef("preferCount"),
	)
	path := map[string]any{
		"get": map[string]any{
			"tags":       []string{t.Name},
			"parameters": getParams,
			"responses":  successResponse("OK", itemArray),
		},
	}
	applyOpenAPIOperationText(path["get"].(map[string]any), summary, description)
	path["get"].(map[string]any)["responses"].(map[string]any)["206"] = map[string]any{"description": "Partial Content"}
	mutable := t.Insertable || t.Updatable || t.Deletable
	if mutable {
		path["post"] = map[string]any{
			"tags":       []string{t.Name},
			"parameters": []map[string]any{openAPIParamRef("body." + t.Name), openAPIParamRef("select"), openAPIParamRef("preferPost")},
			"responses":  openAPIStatusResponse("201", "Created"),
		}
		applyOpenAPIOperationText(path["post"].(map[string]any), summary, description)
	}
	if mutable {
		patchParams := append([]map[string]any{}, rowFilterRefs...)
		patchParams = append(patchParams, openAPIParamRef("body."+t.Name), openAPIParamRef("preferReturn"))
		path["patch"] = map[string]any{
			"tags":       []string{t.Name},
			"parameters": patchParams,
			"responses":  openAPIStatusResponse("204", "No Content"),
		}
		applyOpenAPIOperationText(path["patch"].(map[string]any), summary, description)
	}
	if mutable {
		deleteParams := append([]map[string]any{}, rowFilterRefs...)
		deleteParams = append(deleteParams, openAPIParamRef("preferReturn"))
		path["delete"] = map[string]any{
			"tags":       []string{t.Name},
			"parameters": deleteParams,
			"responses":  openAPIStatusResponse("204", "No Content"),
		}
		applyOpenAPIOperationText(path["delete"].(map[string]any), summary, description)
	}
	return path
}

func (t Table) openAPIPathValue() jsonObject {
	summary, description := openAPISummaryDescription(t.Description)
	rowFilterRefs := make([]map[string]any, 0, len(t.Columns))
	for _, col := range t.Columns {
		rowFilterRefs = append(rowFilterRefs, openAPIParamRef("rowFilter."+t.Name+"."+col.Name))
	}
	itemArray := map[string]any{
		"type":  "array",
		"items": map[string]any{"$ref": "#/definitions/" + t.Name},
	}
	getParams := append([]map[string]any{}, rowFilterRefs...)
	getParams = append(getParams,
		openAPIParamRef("select"),
		openAPIParamRef("order"),
		openAPIParamRef("range"),
		openAPIParamRef("rangeUnit"),
		openAPIParamRef("offset"),
		openAPIParamRef("limit"),
		openAPIParamRef("preferCount"),
	)
	getOp := map[string]any{
		"tags":       []string{t.Name},
		"parameters": getParams,
		"responses":  successResponse("OK", itemArray),
	}
	applyOpenAPIOperationText(getOp, summary, description)
	getOp["responses"].(map[string]any)["206"] = map[string]any{"description": "Partial Content"}
	path := jsonObject{{key: "get", value: getOp}}
	mutable := t.Insertable || t.Updatable || t.Deletable
	if mutable {
		postOp := map[string]any{
			"tags":       []string{t.Name},
			"parameters": []map[string]any{openAPIParamRef("body." + t.Name), openAPIParamRef("select"), openAPIParamRef("preferPost")},
			"responses":  openAPIStatusResponse("201", "Created"),
		}
		applyOpenAPIOperationText(postOp, summary, description)
		path = append(path, jsonField("post", postOp))

		deleteParams := append([]map[string]any{}, rowFilterRefs...)
		deleteParams = append(deleteParams, openAPIParamRef("preferReturn"))
		deleteOp := map[string]any{
			"tags":       []string{t.Name},
			"parameters": deleteParams,
			"responses":  openAPIStatusResponse("204", "No Content"),
		}
		applyOpenAPIOperationText(deleteOp, summary, description)
		path = append(path, jsonField("delete", deleteOp))

		patchParams := append([]map[string]any{}, rowFilterRefs...)
		patchParams = append(patchParams, openAPIParamRef("body."+t.Name), openAPIParamRef("preferReturn"))
		patchOp := map[string]any{
			"tags":       []string{t.Name},
			"parameters": patchParams,
			"responses":  openAPIStatusResponse("204", "No Content"),
		}
		applyOpenAPIOperationText(patchOp, summary, description)
		path = append(path, jsonField("patch", patchOp))
	}
	return path
}

func (r Routine) OpenAPISchema() map[string]any {
	properties := map[string]any{}
	var required []string
	for _, param := range r.Params {
		prop := openAPITypeSchema(param.Type)
		prop["format"] = openAPIFormat(param.Type)
		properties[param.Name] = prop
		if param.Required {
			required = append(required, param.Name)
		}
	}
	schema := map[string]any{"type": "object"}
	if len(properties) > 0 {
		schema["properties"] = properties
	}
	if r.Description != "" {
		schema["description"] = r.Description
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func (r Routine) OpenAPIPath() map[string]any {
	summary, description := openAPISummaryDescription(r.Description)
	params := make([]map[string]any, 0, len(r.Params))
	for _, param := range r.Params {
		params = append(params, openAPIRoutineQueryParam(param))
	}
	responses := openAPIStatusResponse("200", "OK")
	postParams := []map[string]any{jsonBodySchemaWithName("args", r.OpenAPISchema()), openAPIParamRef("preferParams")}
	produces := []string{"application/json", "application/vnd.pgrst.object+json;nulls=stripped", "application/vnd.pgrst.object+json"}
	path := map[string]any{
		"post": map[string]any{
			"tags":       []string{"(rpc) " + r.Name},
			"produces":   produces,
			"parameters": postParams,
			"responses":  responses,
		},
	}
	applyOpenAPIOperationText(path["post"].(map[string]any), summary, description)
	if !strings.EqualFold(r.Volatility, "volatile") {
		path["get"] = map[string]any{
			"tags":      []string{"(rpc) " + r.Name},
			"produces":  produces,
			"responses": responses,
		}
		if len(params) > 0 {
			path["get"].(map[string]any)["parameters"] = params
		}
		applyOpenAPIOperationText(path["get"].(map[string]any), summary, description)
	}
	return path
}

func openAPIRootPath() map[string]any {
	return map[string]any{
		"get": map[string]any{
			"tags":     []string{"Introspection"},
			"summary":  "OpenAPI description (this document)",
			"produces": []string{"application/openapi+json", "application/json"},
			"responses": map[string]any{
				"200": map[string]any{"description": "OK"},
			},
		},
	}
}

func openAPISummaryDescription(raw string) (string, string) {
	if raw == "" {
		return "", ""
	}
	summary, rest, _ := strings.Cut(raw, "\n")
	return summary, strings.TrimLeft(rest, "\n")
}

func applyOpenAPIOperationText(op map[string]any, summary, description string) {
	if summary != "" {
		op["summary"] = summary
	}
	if description != "" {
		op["description"] = description
	}
}

func parseRoutineSettings(raw []string) (map[string]string, string) {
	settings := map[string]string{}
	isolation := ""
	for _, item := range raw {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" {
			continue
		}
		settings[key] = value
		if strings.EqualFold(key, "default_transaction_isolation") {
			isolation = strings.ToLower(value)
		}
	}
	if len(settings) == 0 {
		settings = nil
	}
	return settings, isolation
}

func loadTables(ctx context.Context, tx db.Tx, schemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
select
  c.oid::bigint as table_oid,
  n.nspname as table_schema,
  c.relname as table_name,
  case c.relkind
    when 'r' then 'BASE TABLE'
    when 'p' then 'PARTITIONED TABLE'
    when 'v' then 'VIEW'
    when 'm' then 'MATERIALIZED VIEW'
    when 'f' then 'FOREIGN TABLE'
    else c.relkind::text
  end as table_type,
  coalesce(obj_description(c.oid), '') as table_description,
  (
    c.relkind in ('r','p')
    or (
      c.relkind in ('v','f')
      and (pg_relation_is_updatable(c.oid::regclass, true) & 8) = 8
    )
  ) as insertable,
  (
    c.relkind in ('r','p')
    or (
      c.relkind in ('v','f')
      and (pg_relation_is_updatable(c.oid::regclass, true) & 4) = 4
    )
  ) as updatable,
  (
    c.relkind in ('r','p')
    or (
      c.relkind in ('v','f')
      and (pg_relation_is_updatable(c.oid::regclass, true) & 16) = 16
    )
  ) as deletable,
  (
    pg_has_role(c.relowner, 'USAGE')
    or has_table_privilege(c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
    or has_any_column_privilege(c.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
  ) as openapi_visible,
  a.attname,
  a.attnum::integer,
  case
    when a.attnum is null then null
    else not (a.attnotnull or t.typtype = 'd' and t.typnotnull)
  end as is_nullable,
  case
    when a.attnum is null then null
    when t.typtype = 'd' and bt.typnamespace = 'pg_catalog'::regnamespace then format_type(bt.oid, null::integer)
    when t.typnamespace = 'pg_catalog'::regnamespace then format_type(a.atttypid, null::integer)
    else format_type(a.atttypid, a.atttypmod)
  end::text as data_type,
  case
    when a.attnum is null then null
    else format_type(a.atttypid, a.atttypmod)
  end::text as nominal_data_type,
  tn.nspname::text as udt_schema,
  t.typname::text as udt_name,
  coalesce(btn.nspname::text, '') as base_schema,
  coalesce(bt.typname::text, '') as base_type,
  information_schema._pg_char_max_length(
    information_schema._pg_truetypid(a.*, t.*),
    information_schema._pg_truetypmod(a.*, t.*)
  )::integer as character_maximum_length,
	  case
	    when a.attnum is null then null
	    when a.attidentity = 'd' then format('nextval(%L)', seq.objid::regclass)
	    when a.attgenerated = 's' then null
	    when ad.adbin is not null then pg_get_expr(ad.adbin, ad.adrelid)::text
	    when t.typtype = 'd' and t.typdefaultbin is not null then pg_get_expr(t.typdefaultbin, 0)
	    when t.typtype = 'd' then null
	    else null
	  end as column_default,
  coalesce(cd.description, '') as column_description,
  coalesce(
    (
      select array_agg(e.enumlabel order by e.enumsortorder)
      from pg_enum e
      where e.enumtypid = coalesce(nullif(t.typbasetype, 0), t.oid)
    ),
    array[]::text[]
  ) as enum_values,
  c.relispartition
from pg_class c
join pg_namespace n on n.oid = c.relnamespace
left join pg_attribute a
  on a.attrelid = c.oid
 and a.attnum > 0
 and not a.attisdropped
left join pg_type t on t.oid = a.atttypid
left join pg_namespace tn on tn.oid = t.typnamespace
left join pg_type bt on bt.oid = t.typbasetype
left join pg_namespace btn on btn.oid = bt.typnamespace
left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
left join pg_depend seq on seq.refobjid = a.attrelid and seq.refobjsubid = a.attnum and seq.deptype = 'i'
left join pg_description cd on cd.objoid = a.attrelid and cd.objsubid = a.attnum and cd.classoid = 'pg_class'::regclass
where n.nspname = any($1::text[])
  and c.relkind in ('r','p','v','m','f')
  and not pg_is_other_temp_schema(c.relnamespace)
order by n.nspname, c.relname, a.attnum`, schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var schema, name, tableType, description string
		var column, dataType, nominalType, udtSchema, udt, baseSchema, baseType, def sql.NullString
		var colDescription string
		var enumValues []string
		var ordinal sql.NullInt64
		var nullable sql.NullBool
		var insertable, updatable, deletable, openAPIVisible, isPartition bool
		var maxLen *int
		if err := rows.Scan(&oid, &schema, &name, &tableType, &description, &insertable, &updatable, &deletable, &openAPIVisible, &column, &ordinal, &nullable, &dataType, &nominalType, &udtSchema, &udt, &baseSchema, &baseType, &maxLen, &def, &colDescription, &enumValues, &isPartition); err != nil {
			return err
		}
		cache.OpenAPIVisibilitySet = true
		key := cacheKey(schema, name)
		tables := cache.Tables
		if isPartition {
			tables = cache.LegacyTables
		}
		table := tables[key]
		if table.Name == "" {
			table = Table{
				OID:            oid,
				Schema:         schema,
				Name:           name,
				Type:           tableType,
				Description:    description,
				Insertable:     insertable,
				Updatable:      updatable,
				Deletable:      deletable,
				OpenAPIVisible: openAPIVisible,
			}
		}
		if column.Valid && column.String != "" {
			table.Columns = append(table.Columns, Column{
				Name:        column.String,
				Type:        dataType.String,
				NominalType: nominalType.String,
				UDTSchema:   udtSchema.String,
				UDTName:     udt.String,
				BaseSchema:  baseSchema.String,
				BaseType:    baseType.String,
				Nullable:    nullable.Valid && nullable.Bool,
				Default:     def.String,
				MaxLength:   maxLen,
				Description: colDescription,
				Enum:        enumValues,
			})
		}
		tables[key] = table
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return loadPrimaryKeys(ctx, tx, schemas, cache)
}

func loadPrimaryKeys(ctx context.Context, tx db.Tx, schemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
select
  ns.nspname,
  cls.relname,
  array_agg(att.attname order by ord.n) as columns
from pg_constraint con
join pg_class cls on cls.oid = con.conrelid
join pg_namespace ns on ns.oid = cls.relnamespace
join unnest(con.conkey) with ordinality as ord(attnum, n) on true
join pg_attribute att on att.attrelid = cls.oid and att.attnum = ord.attnum
where con.contype = 'p'
  and ns.nspname = any($1::text[])
group by ns.nspname, cls.relname`, schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var schema, table string
		var cols []string
		if err := rows.Scan(&schema, &table, &cols); err != nil {
			return err
		}
		key := cacheKey(schema, table)
		tables := cache.Tables
		t, ok := tables[key]
		if !ok {
			tables = cache.LegacyTables
			t, ok = tables[key]
		}
		if !ok {
			continue
		}
		t.PrimaryKey = cols
		tables[key] = t
	}
	return rows.Err()
}

func loadDataRepresentations(ctx context.Context, tx db.Tx, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
select
  c.castsource::regtype::text as source_type,
  c.casttarget::regtype::text as target_type,
  c.castfunc::regproc::text as cast_function
from pg_catalog.pg_cast c
join pg_catalog.pg_type src_t on c.castsource = src_t.oid
join pg_catalog.pg_type dst_t on c.casttarget = dst_t.oid
where c.castcontext = 'i'
  and c.castmethod = 'f'
  and has_function_privilege(c.castfunc, 'execute')
  and (
    (src_t.typtype = 'd' and c.casttarget in ('json'::regtype::oid, 'text'::regtype::oid))
    or
    (dst_t.typtype = 'd' and c.castsource in ('json'::regtype::oid, 'text'::regtype::oid))
  )
order by source_type, target_type`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rep DataRepresentation
		if err := rows.Scan(&rep.SourceType, &rep.TargetType, &rep.Function); err != nil {
			return err
		}
		cache.Representations[representationKey(rep.SourceType, rep.TargetType)] = rep
	}
	return rows.Err()
}

func loadRelationships(ctx context.Context, tx db.Tx, schemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
select
  src_ns.nspname as source_schema,
  src.relname as source_table,
  tgt_ns.nspname as target_schema,
  tgt.relname as target_table,
  con.conname,
  exists (
    select 1
    from pg_constraint uniq
    where uniq.conrelid = con.conrelid
      and uniq.contype in ('p', 'u')
      and (
        select array_agg(u.attnum order by u.attnum)
        from unnest(uniq.conkey) as u(attnum)
      ) = (
        select array_agg(f.attnum order by f.attnum)
        from unnest(con.conkey) as f(attnum)
      )
  ) as source_columns_unique,
  array_agg(src_att.attname order by src_ord.n) as source_columns,
  array_agg(tgt_att.attname order by tgt_ord.n) as target_columns
from pg_constraint con
join pg_class src on src.oid = con.conrelid
join pg_namespace src_ns on src_ns.oid = src.relnamespace
join pg_class tgt on tgt.oid = con.confrelid
join pg_namespace tgt_ns on tgt_ns.oid = tgt.relnamespace
join unnest(con.conkey) with ordinality as src_ord(attnum, n) on true
join unnest(con.confkey) with ordinality as tgt_ord(attnum, n) on tgt_ord.n = src_ord.n
join pg_attribute src_att on src_att.attrelid = src.oid and src_att.attnum = src_ord.attnum
join pg_attribute tgt_att on tgt_att.attrelid = tgt.oid and tgt_att.attnum = tgt_ord.attnum
where con.contype = 'f'
  and src_ns.nspname not in ('pg_catalog', 'information_schema')
  and tgt_ns.nspname not in ('pg_catalog', 'information_schema')
  and cardinality($1::text[]) >= 0
group by src_ns.nspname, src.relname, tgt_ns.nspname, tgt.relname, con.conname, con.conrelid, con.conkey
order by src_ns.nspname, src.relname, con.conname`, schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sourceSchema, sourceTable, targetSchema, targetTable, constraint string
		var sourceColumns, targetColumns []string
		var sourceColumnsUnique bool
		if err := rows.Scan(&sourceSchema, &sourceTable, &targetSchema, &targetTable, &constraint, &sourceColumnsUnique, &sourceColumns, &targetColumns); err != nil {
			return err
		}
		forward := Relationship{
			Constraint:    constraint,
			SourceSchema:  sourceSchema,
			SourceTable:   sourceTable,
			TargetSchema:  targetSchema,
			TargetTable:   targetTable,
			SourceColumns: sourceColumns,
			TargetColumns: targetColumns,
			ToOne:         true,
			OneToOne:      sourceColumnsUnique,
		}
		inverse := Relationship{
			Constraint:    constraint,
			SourceSchema:  targetSchema,
			SourceTable:   targetTable,
			TargetSchema:  sourceSchema,
			TargetTable:   sourceTable,
			SourceColumns: targetColumns,
			TargetColumns: sourceColumns,
			ToOne:         sourceColumnsUnique,
			OneToOne:      sourceColumnsUnique,
			Inverse:       true,
		}
		cache.Relationships[cacheKey(sourceSchema, sourceTable)] = append(cache.Relationships[cacheKey(sourceSchema, sourceTable)], forward)
		cache.Relationships[cacheKey(targetSchema, targetTable)] = append(cache.Relationships[cacheKey(targetSchema, targetTable)], inverse)
	}
	return rows.Err()
}

type viewKeyDependency struct {
	TableSchema    string
	TableName      string
	ViewSchema     string
	ViewName       string
	Constraint     string
	ConstraintType string
	Columns        []viewKeyDependencyColumn
}

type viewKeyDependencyColumn struct {
	TableColumn string   `json:"table_column"`
	ViewColumns []string `json:"view_columns"`
}

func loadViewKeyDependencies(ctx context.Context, tx db.Tx, schemas, dependencySchemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
with recursive
pks_fks as (
  select
    contype::text as contype,
    conname,
    array_length(conkey, 1) as ncol,
    conrelid as resorigtbl,
    col as resorigcol,
    ord
  from pg_constraint
  left join lateral unnest(conkey) with ordinality as _(col, ord) on true
  where contype in ('p', 'f')
  union
  select
    concat(contype, '_ref') as contype,
    conname,
    array_length(confkey, 1) as ncol,
    confrelid,
    col,
    ord
  from pg_constraint
  left join lateral unnest(confkey) with ordinality as _(col, ord) on true
  where contype = 'f'
),
views as (
  select
    c.oid as view_id,
    c.relnamespace as view_schema_id,
    n.nspname as view_schema,
    c.relname as view_name,
    r.ev_action as view_definition
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
  join pg_rewrite r on r.ev_class = c.oid
  where c.relkind in ('v', 'm')
    and n.nspname = any($2::text[])
),
transform_json as (
  select
    view_id, view_schema_id, view_schema, view_name,
    replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      regexp_replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
      replace(
        view_definition::text,
        '<>'              , '()'
      ), ','               , ''
      ), E'\\{'            , ''
      ), E'\\}'            , ''
      ), ' :targetList '   , ',"targetList":'
      ), ' :resno '        , ',"resno":'
      ), ' :resorigtbl '   , ',"resorigtbl":'
      ), ' :resorigcol '   , ',"resorigcol":'
      ), '{'               , '{ :'
      ), '(('              , '{(('
      ), '({'              , '{({'
      ), ' :[^}{,]+'       , ',"":'              , 'g'
      ), ',"":}'           , '}'
      ), ',"":,'           , ','
      ), '{('              , '('
      ), '{,'              , '{'
      ), '('               , '['
      ), ')'               , ']'
      ), ' '               , ','
    )::json as view_definition
  from views
),
target_entries as (
  select
    view_id, view_schema_id, view_schema, view_name,
    json_array_elements(view_definition->0->'targetList') as entry
  from transform_json
),
results as (
  select
    view_id, view_schema_id, view_schema, view_name,
    (entry->>'resno')::int as view_column,
    (entry->>'resorigtbl')::oid as resorigtbl,
    (entry->>'resorigcol')::int as resorigcol
  from target_entries
),
recursion(view_id, view_schema_id, view_schema, view_name, view_column, resorigtbl, resorigcol, is_cycle, path) as (
  select
    r.*,
    false,
    array[resorigtbl]
  from results r
  where view_schema = any($1::text[])
  union all
  select
    view.view_id,
    view.view_schema_id,
    view.view_schema,
    view.view_name,
    view.view_column,
    tab.resorigtbl,
    tab.resorigcol,
    tab.resorigtbl = any(path),
    path || tab.resorigtbl
  from recursion view
  join results tab on view.resorigtbl = tab.view_id and view.resorigcol = tab.view_column
  where not is_cycle
),
repeated_references as (
  select
    view_id,
    view_schema,
    view_name,
    resorigtbl,
    resorigcol,
    array_agg(attname order by attname) as view_columns
  from recursion
  join pg_attribute vcol on vcol.attrelid = view_id and vcol.attnum = view_column
  group by view_id, view_schema, view_name, resorigtbl, resorigcol
)
select
  sch.nspname as table_schema,
  tbl.relname as table_name,
  rep.view_schema,
  rep.view_name,
  pks_fks.conname as constraint_name,
  pks_fks.contype as constraint_type,
  jsonb_agg(jsonb_build_object('table_column', col.attname, 'view_columns', view_columns) order by pks_fks.ord)::text as column_dependencies
from repeated_references rep
join pks_fks using (resorigtbl, resorigcol)
join pg_class tbl on tbl.oid = rep.resorigtbl
join pg_attribute col on col.attrelid = tbl.oid and col.attnum = rep.resorigcol
join pg_namespace sch on sch.oid = tbl.relnamespace
group by sch.nspname, tbl.relname, rep.view_schema, rep.view_name, pks_fks.conname, pks_fks.contype, pks_fks.ncol
having ncol = array_length(array_agg(row(col.attname, view_columns) order by pks_fks.ord), 1)`, schemas, dependencySchemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	var deps []viewKeyDependency
	for rows.Next() {
		var dep viewKeyDependency
		var columnsRaw string
		if err := rows.Scan(&dep.TableSchema, &dep.TableName, &dep.ViewSchema, &dep.ViewName, &dep.Constraint, &dep.ConstraintType, &columnsRaw); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(columnsRaw), &dep.Columns); err != nil {
			return err
		}
		deps = append(deps, dep)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	applyViewKeyDependencies(cache, deps)
	return nil
}

func applyViewKeyDependencies(cache *SchemaCache, deps []viewKeyDependency) {
	type depKey struct {
		schema     string
		table      string
		constraint string
		depType    string
	}
	indexed := map[depKey][]viewKeyDependency{}
	for _, dep := range deps {
		viewKey := cacheKey(dep.ViewSchema, dep.ViewName)
		view, ok := cache.Tables[viewKey]
		if !ok {
			continue
		}
		if dep.ConstraintType == "p" {
			for _, col := range dep.Columns {
				if len(col.ViewColumns) == 0 {
					continue
				}
				if !contains(view.PrimaryKey, col.ViewColumns[0]) {
					view.PrimaryKey = append(view.PrimaryKey, col.ViewColumns[0])
				}
			}
			cache.Tables[viewKey] = view
		}
		indexed[depKey{schema: dep.TableSchema, table: dep.TableName, constraint: dep.Constraint, depType: dep.ConstraintType}] = append(indexed[depKey{schema: dep.TableSchema, table: dep.TableName, constraint: dep.Constraint, depType: dep.ConstraintType}], dep)
	}

	var baseRels []Relationship
	for _, rels := range cache.Relationships {
		baseRels = append(baseRels, rels...)
	}
	for _, rel := range baseRels {
		sourceDepType := "f"
		targetDepType := "f_ref"
		if rel.Inverse {
			sourceDepType = "f_ref"
			targetDepType = "f"
		}
		sourceDeps := indexed[depKey{schema: rel.SourceSchema, table: rel.SourceTable, constraint: rel.Constraint, depType: sourceDepType}]
		targetDeps := indexed[depKey{schema: rel.TargetSchema, table: rel.TargetTable, constraint: rel.Constraint, depType: targetDepType}]
		for _, sourceDep := range sourceDeps {
			for _, sourceCols := range expandViewColumnMappings(sourceDep, rel.SourceColumns) {
				viewRel := rel
				viewRel.SourceSchema = sourceDep.ViewSchema
				viewRel.SourceTable = sourceDep.ViewName
				viewRel.SourceColumns = sourceCols
				appendRelationshipOnce(cache, viewRel)
				for _, targetDep := range targetDeps {
					for _, targetCols := range expandViewColumnMappings(targetDep, rel.TargetColumns) {
						viewViewRel := viewRel
						viewViewRel.TargetSchema = targetDep.ViewSchema
						viewViewRel.TargetTable = targetDep.ViewName
						viewViewRel.TargetColumns = targetCols
						appendRelationshipOnce(cache, viewViewRel)
					}
				}
			}
		}
		for _, targetDep := range targetDeps {
			for _, targetCols := range expandViewColumnMappings(targetDep, rel.TargetColumns) {
				tableViewRel := rel
				tableViewRel.TargetSchema = targetDep.ViewSchema
				tableViewRel.TargetTable = targetDep.ViewName
				tableViewRel.TargetColumns = targetCols
				appendRelationshipOnce(cache, tableViewRel)
			}
		}
	}
}

func expandViewColumnMappings(dep viewKeyDependency, tableCols []string) [][]string {
	mapped := make([][]string, 0, len(tableCols))
	for _, tableCol := range tableCols {
		var viewCols []string
		for _, col := range dep.Columns {
			if col.TableColumn == tableCol {
				viewCols = append(viewCols, col.ViewColumns...)
			}
		}
		if len(viewCols) == 0 {
			return nil
		}
		mapped = append(mapped, viewCols)
	}
	var out [][]string
	var walk func(int, []string)
	walk = func(i int, current []string) {
		if i == len(mapped) {
			out = append(out, append([]string{}, current...))
			return
		}
		for _, col := range mapped[i] {
			walk(i+1, append(current, col))
		}
	}
	walk(0, nil)
	return out
}

func appendRelationshipOnce(cache *SchemaCache, rel Relationship) {
	key := cacheKey(rel.SourceSchema, rel.SourceTable)
	for _, existing := range cache.Relationships[key] {
		if relationshipsEqual(existing, rel) {
			return
		}
	}
	cache.Relationships[key] = append(cache.Relationships[key], rel)
}

func relationshipsEqual(a, b Relationship) bool {
	return a.Constraint == b.Constraint &&
		a.SourceSchema == b.SourceSchema &&
		a.SourceTable == b.SourceTable &&
		a.TargetSchema == b.TargetSchema &&
		a.TargetTable == b.TargetTable &&
		a.ToOne == b.ToOne &&
		a.OneToOne == b.OneToOne &&
		a.Inverse == b.Inverse &&
		junctionsEqual(a.Junction, b.Junction) &&
		equalStrings(a.SourceColumns, b.SourceColumns) &&
		equalStrings(a.TargetColumns, b.TargetColumns)
}

func junctionsEqual(a, b *Junction) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Schema == b.Schema &&
		a.Table == b.Table &&
		a.SourceConstraint == b.SourceConstraint &&
		a.TargetConstraint == b.TargetConstraint &&
		equalStrings(a.SourceColumns, b.SourceColumns) &&
		equalStrings(a.TargetColumns, b.TargetColumns) &&
		equalStrings(a.SourceFKCols, b.SourceFKCols) &&
		equalStrings(a.TargetFKCols, b.TargetFKCols)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func loadRoutines(ctx context.Context, tx db.Tx, schemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
select
  p.oid::bigint,
  n.nspname,
  p.proname,
  coalesce(obj_description(p.oid, 'pg_class'), obj_description(p.oid, 'pg_proc'), ''),
  case p.provolatile when 'i' then 'immutable' when 's' then 'stable' else 'volatile' end,
  p.proretset,
  coalesce(t.typname, ''),
  coalesce(tn.nspname, ''),
  coalesce(bt.typname, ''),
  coalesce(btn.nspname, ''),
  coalesce(p.proargnames, array[]::text[]),
  coalesce(array(select pg_catalog.format_type(typ, null) from unnest(coalesce(p.proallargtypes, p.proargtypes::oid[])) typ), array[]::text[]),
  coalesce(array(select mode::text from unnest(coalesce(p.proargmodes, array_fill('i'::"char", array[cardinality(p.proargtypes)]))) mode), array[]::text[]),
  p.pronargdefaults,
  p.provariadic <> 0,
  coalesce(p.proconfig, array[]::text[]),
  has_function_privilege(p.oid, 'execute')
from pg_proc p
join pg_namespace n on n.oid = p.pronamespace
left join pg_type t on t.oid = p.prorettype
left join pg_namespace tn on tn.oid = t.typnamespace
left join pg_type bt on bt.oid = t.typbasetype
left join pg_namespace btn on btn.oid = bt.typnamespace
where n.nspname = any($1::text[])
  and p.prokind = 'f'
  and p.prorettype <> 'trigger'::regtype
order by n.nspname, p.proname`, schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var routine Routine
		var names []string
		var types []string
		var modes []string
		var defaultCount int
		var hasVariadic bool
		var settings []string
		if err := rows.Scan(&routine.OID, &routine.Schema, &routine.Name, &routine.Description, &routine.Volatility, &routine.ReturnsSet, &routine.ReturnType, &routine.ReturnTypeSchema, &routine.ReturnBaseType, &routine.ReturnBaseSchema, &names, &types, &modes, &defaultCount, &hasVariadic, &settings, &routine.OpenAPIVisible); err != nil {
			return err
		}
		cache.OpenAPIVisibilitySet = true
		routine.FunctionSettings, routine.IsolationLevel = parseRoutineSettings(settings)
		inputCount := 0
		for i := range types {
			mode := routineArgMode(modes, i)
			if routineArgModeIsInput(mode) {
				inputCount++
			}
		}
		requiredUntil := inputCount - defaultCount
		if requiredUntil < 0 {
			requiredUntil = 0
		}
		inputIndex := 0
		for i, typ := range types {
			name := ""
			if i < len(names) {
				name = names[i]
			}
			if typ == "" {
				typ = "text"
			}
			mode := routineArgMode(modes, i)
			if routineArgModeIsInput(mode) {
				routine.Params = append(routine.Params, RoutineParam{
					Name:     name,
					Type:     typ,
					Required: inputIndex < requiredUntil,
					Variadic: mode == "v" || (hasVariadic && inputIndex == inputCount-1),
				})
				inputIndex++
			}
			if routineArgModeIsOutput(mode) {
				routine.OutParams = append(routine.OutParams, RoutineParam{Name: name, Type: typ})
			}
		}
		if !routineCallable(routine.Params) && !routineComputedFieldCandidate(cache, routine) {
			continue
		}
		cache.Routines = append(cache.Routines, routine)
	}
	return rows.Err()
}

func routineArgMode(modes []string, idx int) string {
	if idx >= 0 && idx < len(modes) && strings.TrimSpace(modes[idx]) != "" {
		return strings.TrimSpace(modes[idx])
	}
	return "i"
}

func routineArgModeIsInput(mode string) bool {
	switch mode {
	case "i", "b", "v":
		return true
	default:
		return false
	}
}

func routineArgModeIsOutput(mode string) bool {
	switch mode {
	case "o", "b", "t":
		return true
	default:
		return false
	}
}

func routineCallable(params []RoutineParam) bool {
	unnamed := 0
	unnamedType := ""
	for _, param := range params {
		if param.Name != "" {
			continue
		}
		unnamed++
		unnamedType = normalizeRPCParamType(param.Type)
	}
	if unnamed == 0 {
		return true
	}
	if unnamed > 1 {
		return false
	}
	switch unnamedType {
	case "bytea", "json", "jsonb", "text", "xml":
		return true
	default:
		return false
	}
}

func routineComputedFieldCandidate(cache *SchemaCache, routine Routine) bool {
	if routine.ReturnsSet || len(routine.Params) != 1 || strings.TrimSpace(routine.Params[0].Name) != "" {
		return false
	}
	if normalizeRPCParamType(routine.Params[0].Type) != "" {
		return false
	}
	if _, ok := cache.Table(routine.ReturnTypeSchema, routine.ReturnType); ok {
		return false
	}
	for _, table := range cache.Tables {
		if routine.Schema == table.Schema && routineParamMatchesRelation(routine.Params[0].Type, table.Schema, table.Name) {
			return true
		}
	}
	return false
}

func loadComputedRelationships(ctx context.Context, tx db.Tx, schemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
select
  fn_ns.nspname as function_schema,
  p.proname as function_name,
  src_ns.nspname as source_schema,
  src.relname as source_table,
  tgt_ns.nspname as target_schema,
  tgt.relname as target_table,
  (not p.proretset or p.prorows = 1) as to_one
from pg_proc p
join pg_namespace fn_ns on fn_ns.oid = p.pronamespace
join pg_type src_type on src_type.oid = p.proargtypes[0]
join pg_class src on src.oid = src_type.typrelid
join pg_namespace src_ns on src_ns.oid = src.relnamespace
join pg_type ret_type on ret_type.oid = p.prorettype
join pg_class tgt on tgt.oid = ret_type.typrelid
join pg_namespace tgt_ns on tgt_ns.oid = tgt.relnamespace
where fn_ns.nspname = any($1::text[])
  and src_ns.nspname = any($1::text[])
  and tgt_ns.nspname = any($1::text[])
  and p.pronargs = 1
  and src.relkind in ('r','v','m','f','p')
  and tgt.relkind in ('r','v','m','f','p')
order by fn_ns.nspname, p.proname`, schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rel Relationship
		if err := rows.Scan(&rel.FunctionSchema, &rel.FunctionName, &rel.SourceSchema, &rel.SourceTable, &rel.TargetSchema, &rel.TargetTable, &rel.ToOne); err != nil {
			return err
		}
		rel.Constraint = rel.FunctionName
		rel.Computed = true
		key := cacheKey(rel.SourceSchema, rel.SourceTable)
		if rel.FunctionName == rel.TargetTable {
			cache.Relationships[key] = removeDetectedRelationshipsToTarget(cache.Relationships[key], rel.TargetSchema, rel.TargetTable)
		}
		cache.Relationships[key] = append(cache.Relationships[key], rel)
	}
	return rows.Err()
}

func removeDetectedRelationshipsToTarget(rels []Relationship, targetSchema, targetTable string) []Relationship {
	out := rels[:0]
	for _, rel := range rels {
		if !rel.Computed && rel.TargetSchema == targetSchema && rel.TargetTable == targetTable {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func loadMediaHandlers(ctx context.Context, tx db.Tx, schemas []string, cache *SchemaCache) error {
	rows, err := tx.Query(ctx, `
with
all_relations as (
  select c.reltype
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
  where c.relkind in ('v','r','m','f','p')
    and n.nspname = any($1::text[])
  union
  select oid
  from pg_type
  where typname = 'anyelement'
),
media_types as (
  select
    t.oid,
    t.typnamespace,
    t.typname as media_type_name,
    lower(t.typname) as media_type,
    case t.typname
      when '*/*' then 'application/octet-stream'
      else lower(t.typname)
    end as resolved_media_type
  from pg_type t
  join pg_type b on t.typbasetype = b.oid
  where t.typbasetype <> 0
    and (t.typname ~* '^[A-Za-z0-9.-]+/[A-Za-z0-9.+-]+$' or t.typname = '*/*')
)
select
  proc_ns.nspname as handler_schema,
  p.proname as handler_name,
  arg_ns.nspname::text as target_schema,
  arg_type.typname::text as target_name,
  media_types.media_type,
  media_types.resolved_media_type,
  media_ns.nspname as media_schema,
  media_types.media_type_name,
  arg_type.typname = 'anyelement' as any_element,
  false as scalar_handler
from media_types
join pg_namespace media_ns on media_ns.oid = media_types.typnamespace
join pg_proc p on p.prorettype = media_types.oid
join pg_namespace proc_ns on proc_ns.oid = p.pronamespace
join pg_aggregate agg on agg.aggfnoid = p.oid
join pg_type arg_type on arg_type.oid = p.proargtypes[0]
join pg_namespace arg_ns on arg_ns.oid = arg_type.typnamespace
where proc_ns.nspname = any($1::text[])
  and p.pronargs = 1
  and arg_type.oid in (select reltype from all_relations)
  and (arg_type.typname = 'anyelement' or arg_ns.nspname = any($1::text[]))
union all
select
  media_ns.nspname as handler_schema,
  media_types.media_type_name as handler_name,
  proc_ns.nspname as target_schema,
  p.proname as target_name,
  media_types.media_type,
  media_types.resolved_media_type,
  media_ns.nspname as media_schema,
  media_types.media_type_name,
  false as any_element,
  true as scalar_handler
from media_types
join pg_namespace media_ns on media_ns.oid = media_types.typnamespace
join pg_proc p on p.prorettype = media_types.oid
join pg_namespace proc_ns on proc_ns.oid = p.pronamespace
where proc_ns.nspname = any($1::text[])
  and p.prokind = 'f'
  and not p.proretset
order by handler_schema, handler_name`, schemas)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var handler MediaHandler
		if err := rows.Scan(
			&handler.Schema,
			&handler.Name,
			&handler.TargetSchema,
			&handler.TargetName,
			&handler.MediaType,
			&handler.ResolvedType,
			&handler.MediaSchema,
			&handler.MediaTypeName,
			&handler.AnyElement,
			&handler.Scalar,
		); err != nil {
			return err
		}
		keySchema, keyName := handler.TargetSchema, handler.TargetName
		if handler.AnyElement {
			keySchema, keyName = "*", "*"
		}
		cache.MediaHandlers[mediaHandlerKey(keySchema, keyName, handler.MediaType)] = handler
	}
	return rows.Err()
}

func addManyToMany(cache *SchemaCache) {
	for _, junction := range cache.Tables {
		var rels []Relationship
		for _, rel := range cache.Relationships[cacheKey(junction.Schema, junction.Name)] {
			if rel.Computed || rel.Junction != nil || !rel.ToOne {
				continue
			}
			if rel.SourceSchema != junction.Schema || rel.SourceTable != junction.Name {
				continue
			}
			target, ok := cache.Table(rel.TargetSchema, rel.TargetTable)
			if !ok || !isManyToManyTargetKind(target.Type) {
				continue
			}
			rels = append(rels, rel)
		}
		if len(rels) < 2 {
			continue
		}
		for i := 0; i < len(rels); i++ {
			for j := i + 1; j < len(rels); j++ {
				a, b := rels[i], rels[j]
				if a.TargetSchema == b.TargetSchema && a.TargetTable == b.TargetTable {
					continue
				}
				if !junctionForeignKeyColumnsCoveredByPrimaryKey(junction, a, b) {
					continue
				}
				relAB := Relationship{
					Constraint:    a.Constraint + "_" + b.Constraint,
					SourceSchema:  a.TargetSchema,
					SourceTable:   a.TargetTable,
					TargetSchema:  b.TargetSchema,
					TargetTable:   b.TargetTable,
					SourceColumns: a.TargetColumns,
					TargetColumns: b.TargetColumns,
					ToOne:         false,
					Junction: &Junction{
						Schema:           junction.Schema,
						Table:            junction.Name,
						SourceConstraint: a.Constraint,
						TargetConstraint: b.Constraint,
						SourceColumns:    a.TargetColumns,
						TargetColumns:    b.TargetColumns,
						SourceFKCols:     a.SourceColumns,
						TargetFKCols:     b.SourceColumns,
					},
				}
				relBA := Relationship{
					Constraint:    b.Constraint + "_" + a.Constraint,
					SourceSchema:  b.TargetSchema,
					SourceTable:   b.TargetTable,
					TargetSchema:  a.TargetSchema,
					TargetTable:   a.TargetTable,
					SourceColumns: b.TargetColumns,
					TargetColumns: a.TargetColumns,
					ToOne:         false,
					Junction: &Junction{
						Schema:           junction.Schema,
						Table:            junction.Name,
						SourceConstraint: b.Constraint,
						TargetConstraint: a.Constraint,
						SourceColumns:    b.TargetColumns,
						TargetColumns:    a.TargetColumns,
						SourceFKCols:     b.SourceColumns,
						TargetFKCols:     a.SourceColumns,
					},
				}
				appendRelationshipOnce(cache, relAB)
				appendRelationshipOnce(cache, relBA)
			}
		}
	}
}

func junctionForeignKeyColumnsCoveredByPrimaryKey(junction Table, a, b Relationship) bool {
	if len(junction.PrimaryKey) == 0 {
		return false
	}
	pk := map[string]bool{}
	for _, col := range junction.PrimaryKey {
		pk[col] = true
	}
	for _, col := range append(append([]string{}, a.SourceColumns...), b.SourceColumns...) {
		if !pk[col] {
			return false
		}
	}
	return true
}

func isBaseRelationKind(kind string) bool {
	return kind == "BASE TABLE" || kind == "PARTITIONED TABLE"
}

func isManyToManyTargetKind(kind string) bool {
	switch kind {
	case "BASE TABLE", "PARTITIONED TABLE", "VIEW", "MATERIALIZED VIEW", "FOREIGN TABLE":
		return true
	default:
		return false
	}
}

func cacheKey(schema, table string) string {
	return schema + "." + table
}

func mediaHandlerKey(schema, relation, mediaType string) string {
	return schema + "." + relation + "|" + strings.ToLower(strings.TrimSpace(mediaType))
}

func swaggerType(pgType string) string {
	switch strings.TrimPrefix(pgType, "_") {
	case "boolean":
		return "boolean"
	case "smallint", "integer", "bigint":
		return "integer"
	case "numeric", "real", "double precision":
		return "number"
	case "ARRAY":
		return "array"
	case "json", "jsonb":
		return "object"
	default:
		if strings.HasSuffix(pgType, "[]") {
			return "array"
		}
		return "string"
	}
}

func openAPITypeSchema(pgType string) map[string]any {
	prop := map[string]any{}
	base, isArray := openAPIArrayBase(pgType)
	if isArray {
		prop["type"] = "array"
		item := map[string]any{}
		if typ := openAPIScalarType(base); typ != "" {
			item["type"] = typ
		}
		prop["items"] = item
		return prop
	}
	if typ := openAPIScalarType(base); typ != "" {
		prop["type"] = typ
	}
	return prop
}

func openAPIColumnType(col Column) string {
	if col.Type != "ARRAY" {
		return col.Type
	}
	base := strings.TrimPrefix(col.UDTName, "_")
	switch base {
	case "bool":
		return "boolean[]"
	case "int2":
		return "smallint[]"
	case "int4":
		return "integer[]"
	case "int8":
		return "bigint[]"
	case "float4":
		return "real[]"
	case "float8":
		return "double precision[]"
	case "varchar":
		return "character varying[]"
	case "bpchar":
		return "character[]"
	default:
		if base == "" {
			return col.Type
		}
		return base + "[]"
	}
}

func openAPIColumnFormat(col Column, pgType string) string {
	if col.UDTSchema != "" && col.UDTSchema != "pg_catalog" && col.UDTName != "" && col.Type != "ARRAY" {
		if pgType == col.UDTName || strings.HasPrefix(pgType, col.UDTName+"(") {
			return col.UDTSchema + "." + pgType
		}
	}
	return openAPIFormat(pgType)
}

func openAPIColumnFormatForProfile(col Column, pgType string, profile compat.Profile) string {
	if profile.IsV12() {
		switch strings.TrimPrefix(pgType, "_") {
		case "smallint", "integer":
			return "integer"
		case "bigint":
			return "bigint"
		}
	}
	return openAPIColumnFormat(col, pgType)
}

func openAPIScalarType(pgType string) string {
	switch strings.TrimPrefix(pgType, "_") {
	case "boolean":
		return "boolean"
	case "smallint", "integer", "bigint":
		return "integer"
	case "numeric", "real", "double precision":
		return "number"
	case "json", "jsonb":
		return ""
	default:
		return "string"
	}
}

func openAPIFormat(pgType string) string {
	switch strings.TrimPrefix(pgType, "_") {
	case "smallint", "integer":
		return "int32"
	case "bigint":
		return "int64"
	}
	return pgType
}

func openAPIArrayBase(pgType string) (string, bool) {
	if strings.HasSuffix(pgType, "[]") {
		return strings.TrimSuffix(pgType, "[]"), true
	}
	if strings.HasPrefix(pgType, "_") {
		return strings.TrimPrefix(pgType, "_"), true
	}
	return pgType, false
}

func openAPIColumnDescription(table Table, col Column, rel Relationship) string {
	var notes []string
	if slicesContains(table.PrimaryKey, col.Name) {
		notes = append(notes, "This is a Primary Key.<pk/>")
	}
	if rel.TargetTable != "" && len(rel.TargetColumns) == 1 {
		notes = append(notes, fmt.Sprintf("This is a Foreign Key to `%s.%s`.<fk table='%s' column='%s'/>", rel.TargetTable, rel.TargetColumns[0], rel.TargetTable, rel.TargetColumns[0]))
	}
	if len(notes) == 0 {
		return col.Description
	}
	note := "Note:\n" + strings.Join(notes, "\n")
	if col.Description != "" {
		return col.Description + "\n\n" + note
	}
	return note
}

func slicesContains(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func openAPIDefaultV12(pgType, raw string) (any, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "nextval(") {
		return nil, false
	}
	base, _ := openAPIArrayBase(pgType)
	switch base {
	case "json", "jsonb", "tsvector":
		return nil, false
	}
	if strings.Contains(lower, "::tsvector") {
		return nil, false
	}
	return openAPIDefault(pgType, raw)
}

func openAPIDefault(pgType, raw string) (any, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	base, _ := openAPIArrayBase(pgType)
	normalized := stripDefaultCast(raw, base)
	switch base {
	case "boolean":
		if v, err := strconv.ParseBool(strings.ToLower(normalized)); err == nil {
			return v, true
		}
	case "smallint", "integer", "bigint":
		if v, err := strconv.ParseInt(normalized, 10, 64); err == nil {
			return v, true
		}
	case "numeric", "real", "double precision":
		if v, err := strconv.ParseFloat(normalized, 64); err == nil {
			return v, true
		}
	}
	if strings.HasPrefix(normalized, "'") && strings.HasSuffix(normalized, "'") && len(normalized) >= 2 {
		normalized = strings.Trim(normalized, "'")
	}
	return normalized, true
}

func stripDefaultCast(raw, pgType string) string {
	suffixes := []string{
		"::" + pgType,
		"::" + pgxTypeName(pgType),
	}
	out := raw
	for _, suffix := range suffixes {
		if strings.HasSuffix(out, suffix) {
			out = strings.TrimSuffix(out, suffix)
		}
	}
	return strings.TrimSpace(out)
}

func pgxTypeName(pgType string) string {
	switch pgType {
	case "character varying":
		return "varchar"
	case "timestamp without time zone":
		return "timestamp"
	case "timestamp with time zone":
		return "timestamptz"
	default:
		return pgType
	}
}

func queryParam(name, description string) map[string]any {
	param := map[string]any{"name": name, "in": "query", "required": false, "type": "string"}
	if description != "" {
		param["description"] = description
	}
	return param
}

func headerParam(name, description string) map[string]any {
	return map[string]any{"name": name, "in": "header", "required": false, "description": description, "type": "string"}
}

func openAPIParamRef(name string) map[string]any {
	return map[string]any{"$ref": "#/parameters/" + name}
}

func openAPIParameterDefinitions(tables []Table, profile compat.Profile) jsonObject {
	preferParams := []string(nil)
	if profile.IsV12() {
		preferParams = []string{"params=single-object"}
	}
	parameters := jsonObject{
		jsonField("preferParams", preferParamValue("Preference", preferParams)),
		jsonField("preferReturn", preferParamValue("Preference", []string{"return=representation", "return=minimal", "return=none"})),
		jsonField("preferCount", preferParamValue("Preference", []string{"count=none"})),
		jsonField("preferPost", preferParamValue("Preference", []string{"return=representation", "return=minimal", "return=none", "resolution=ignore-duplicates", "resolution=merge-duplicates"})),
		jsonField("select", queryParamValue("select", "Filtering Columns")),
		jsonField("on_conflict", queryParamValue("on_conflict", "On Conflict")),
		jsonField("order", queryParamValue("order", "Ordering")),
		jsonField("range", headerParamValue("Range", "Limiting and Pagination")),
		jsonField("rangeUnit", jsonObject{
			{key: "name", value: "Range-Unit"},
			{key: "description", value: "Limiting and Pagination"},
			{key: "required", value: false},
			{key: "default", value: "items"},
			{key: "in", value: "header"},
			{key: "type", value: "string"},
		}),
		jsonField("offset", queryParamValue("offset", "Limiting and Pagination")),
		jsonField("limit", queryParamValue("limit", "Limiting and Pagination")),
	}
	for _, table := range tables {
		parameters = append(parameters, jsonField("body."+table.Name, bodyParamDefinitionValue(table.Name, map[string]any{"$ref": "#/definitions/" + table.Name})))
		for _, col := range table.Columns {
			key := "rowFilter." + table.Name + "." + col.Name
			parameters = append(parameters, jsonField(key, queryParamValue(col.Name, col.Description)))
		}
	}
	return parameters
}

func queryParamValue(name, description string) jsonObject {
	param := jsonObject{{key: "name", value: name}}
	if description != "" {
		param = append(param, jsonField("description", description))
	}
	return append(param,
		jsonField("required", false),
		jsonField("in", "query"),
		jsonField("type", "string"),
	)
}

func headerParamValue(name, description string) jsonObject {
	param := jsonObject{{key: "name", value: name}}
	if description != "" {
		param = append(param, jsonField("description", description))
	}
	return append(param,
		jsonField("required", false),
		jsonField("in", "header"),
		jsonField("type", "string"),
	)
}

func preferParamValue(description string, values []string) jsonObject {
	param := jsonObject{
		{key: "name", value: "Prefer"},
		{key: "description", value: description},
		{key: "required", value: false},
	}
	if len(values) > 0 {
		param = append(param, jsonField("enum", values))
	}
	return append(param,
		jsonField("in", "header"),
		jsonField("type", "string"),
	)
}

func bodyParamDefinitionValue(name string, schema map[string]any) jsonObject {
	return jsonObject{
		{key: "name", value: name},
		{key: "description", value: name},
		{key: "required", value: false},
		{key: "in", value: "body"},
		{key: "schema", value: schema},
	}
}

func preferParam(description string, values []string) map[string]any {
	param := headerParam("Prefer", description)
	if len(values) > 0 {
		param["enum"] = values
	}
	return param
}

func openAPIRoutineQueryParam(param RoutineParam) map[string]any {
	out := map[string]any{
		"name":     param.Name,
		"in":       "query",
		"required": param.Required,
		"format":   openAPIFormat(param.Type),
	}
	if param.Variadic {
		base, _ := openAPIArrayBase(param.Type)
		delete(out, "format")
		out["type"] = "array"
		out["collectionFormat"] = "multi"
		items := map[string]any{}
		if typ := openAPIScalarType(base); typ != "" {
			items["type"] = typ
		}
		items["format"] = openAPIFormat(base)
		out["items"] = items
		return out
	}
	typ := openAPIScalarType(param.Type)
	if typ == "" || typ == "array" {
		typ = "string"
	}
	out["type"] = typ
	return out
}

func jsonBodyRef(name string) map[string]any {
	return jsonBodySchema(map[string]any{"$ref": "#/definitions/" + name})
}

func jsonBodySchema(schema map[string]any) map[string]any {
	return jsonBodySchemaWithName("payload", schema)
}

func jsonBodySchemaWithName(name string, schema map[string]any) map[string]any {
	return map[string]any{"name": name, "in": "body", "required": true, "schema": schema}
}

func successResponse(description string, schema map[string]any) map[string]any {
	return map[string]any{"200": map[string]any{"description": description, "schema": schema}}
}

func openAPIStatusResponse(status, description string) map[string]any {
	return map[string]any{status: map[string]any{"description": description}}
}

func contains(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
