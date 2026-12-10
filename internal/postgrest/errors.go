package postgrest

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type Error struct {
	Status    int
	Code      string
	Message   string
	Details   any
	Hint      any
	Headers   []ResponseHeader
	Dedicated bool
	RawBody   []byte
}

type ResponseHeader struct {
	Name  string
	Value string
}

func (e *Error) Error() string {
	return e.Message
}

func BadRequestf(format string, args ...any) error {
	return &Error{Status: http.StatusBadRequest, Code: "PGRST100", Message: fmt.Sprintf(format, args...)}
}

func ParseError(message, details string) error {
	return &Error{Status: http.StatusBadRequest, Code: "PGRST100", Message: message, Details: details}
}

func RangeNotSatisfiablef(format string, args ...any) error {
	return &Error{
		Status:  http.StatusRequestedRangeNotSatisfiable,
		Code:    "PGRST103",
		Message: "Requested range not satisfiable",
		Details: fmt.Sprintf(format, args...),
	}
}

func InvalidFilters() error {
	return &Error{
		Status:  http.StatusMethodNotAllowed,
		Code:    "PGRST105",
		Message: "Filters must include all and only primary key columns with 'eq' operators",
	}
}

func PutLimitNotAllowed() error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST114",
		Message: "limit/offset querystring parameters are not allowed for PUT",
	}
}

func PutMatchingPKError() error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST115",
		Message: "Payload values do not match URL in primary key column(s)",
	}
}

func InvalidPreferences(invalid []string) error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST122",
		Message: "Invalid preferences given with handling=strict",
		Details: "Invalid preferences: " + strings.Join(invalid, ", "),
	}
}

func NotEmbedded(resource string) error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST108",
		Message: fmt.Sprintf("'%s' is not an embedded resource in this request", resource),
		Hint:    fmt.Sprintf("Verify that '%s' is included in the 'select' query parameter.", resource),
	}
}

func RelatedOrderNotToOne(origin, target string) error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST118",
		Message: fmt.Sprintf("A related order on '%s' is not possible", target),
		Details: fmt.Sprintf("'%s' and '%s' do not form a many-to-one or one-to-one relationship", origin, target),
	}
}

func SpreadNotToOne(origin, target string) error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST119",
		Message: fmt.Sprintf("A spread operation on '%s' is not possible", target),
		Details: fmt.Sprintf("'%s' and '%s' do not form a many-to-one or one-to-one relationship", origin, target),
	}
}

func AggregatesNotAllowed() error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST123",
		Message: "Use of aggregate functions is not allowed",
	}
}

func SpreadAggregateNotImplemented() error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST127",
		Message: "Feature not implemented",
		Details: "Aggregates are not implemented for one-to-many or many-to-many spreads.",
	}
}

func SafeUpdateMissingWhere(method string) error {
	action := "UPDATE"
	if method == http.MethodDelete {
		action = "DELETE"
	}
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "21000",
		Message: action + " requires a WHERE clause",
	}
}

func OpenAPIDisabled() error {
	return &Error{
		Status:  http.StatusNotFound,
		Code:    "PGRST126",
		Message: "Root endpoint metadata is disabled",
	}
}

func TableNotFound(schema, relation string) error {
	return TableNotFoundHint(schema, relation, nil)
}

func TableNotFoundHint(schema, relation string, hint any) error {
	return &Error{
		Status:  http.StatusNotFound,
		Code:    "PGRST205",
		Message: fmt.Sprintf("Could not find the table '%s.%s' in the schema cache", schema, relation),
		Hint:    hint,
	}
}

func ColumnNotFound(relation, column string) error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "42703",
		Message: fmt.Sprintf("column %s.%s does not exist", relation, column),
	}
}

func ColumnNotFoundInSchemaCache(relation, column string) error {
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST204",
		Message: fmt.Sprintf("Could not find the '%s' column of '%s' in the schema cache", column, relation),
	}
}

func RoutineNotFound(schema, routine string) error {
	return &Error{
		Status:  http.StatusNotFound,
		Code:    "PGRST202",
		Message: fmt.Sprintf("Could not find the function %s.%s in the schema cache", schema, routine),
	}
}

func RoutineNotFoundSearch(schema, routine, searched, messageSuffix string, hint any) error {
	return &Error{
		Status:  http.StatusNotFound,
		Code:    "PGRST202",
		Message: fmt.Sprintf("Could not find the function %s.%s%s in the schema cache", schema, routine, messageSuffix),
		Details: fmt.Sprintf("Searched for the function %s.%s %s, but no matches were found in the schema cache.", schema, routine, searched),
		Hint:    hint,
	}
}

func AmbiguousRPC(procs []string) error {
	return &Error{
		Status:  http.StatusMultipleChoices,
		Code:    "PGRST203",
		Message: "Could not choose the best candidate function between: " + strings.Join(procs, ", "),
		Hint:    "Try renaming the parameters or the function itself in the database so function overloading can be resolved",
	}
}

func Status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return http.StatusBadRequest
}

func Dedicated(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Dedicated
}
