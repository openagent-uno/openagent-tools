package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	GoogleCalendarMCPEndpoint = "https://calendarmcp.googleapis.com/mcp/v1self"
	calendarMCPListCalendars  = "files.google_calendar_mcp.calendars.list"
	calendarMCPListEvents     = "files.google_calendar_mcp.events.list"
)

type GoogleCalendarMCPAdapter struct{ doer HTTPDoer }

// NewGoogleCalendarMCPAdapter uses the official self-mode endpoint and only
// the two reviewed read operations.
func NewGoogleCalendarMCPAdapter(doer HTTPDoer) (*GoogleCalendarMCPAdapter, error) {
	if doer == nil {
		return nil, errors.New("Google Calendar MCP transport is required")
	}
	return &GoogleCalendarMCPAdapter{doer: doer}, nil
}

func (*GoogleCalendarMCPAdapter) Provider() string              { return oauth.GoogleCalendarMCPProvider }
func (*GoogleCalendarMCPAdapter) Capability() domain.Capability { return domain.Files }

func (*GoogleCalendarMCPAdapter) OperationScopesGranted(granted []string, operation string) bool {
	return (operation == calendarMCPListCalendars || operation == calendarMCPListEvents) && oauth.HasGoogleCalendarMCPScopes(granted)
}

func (a *GoogleCalendarMCPAdapter) Operations() []domain.Operation {
	operation := func(name, remote, description string, properties map[string]any) domain.Operation {
		properties["connection_id"] = calendarStringSchema(128)
		properties["provider"] = map[string]any{"type": "string", "enum": []string{a.Provider()}}
		properties["page_size"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 50}
		properties["page_token"] = calendarStringSchema(4096)
		schema, _ := json.Marshal(calendarObjectSchema(properties))
		return domain.Operation{
			Name: name, Description: description, Provider: a.Provider(), Capability: a.Capability(),
			Risk: domain.RiskRead, Mode: domain.OperationTyped, InputSchema: schema,
			RequiredScopes: []string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsReadOnlyScope},
			Retry:          domain.RetryPolicy{MaxAttempts: 1},
			Preview:        domain.ActionPreview{Method: http.MethodPost, Path: "/mcp/v1self#tools/call:" + remote, Summary: description},
		}
	}
	return []domain.Operation{
		operation(calendarMCPListCalendars, "list_calendars", "List calendars and return calendar IDs, titles and time zones.", map[string]any{}),
		operation(calendarMCPListEvents, "list_events", "List scheduled events in a calendar. Omit the calendar ID for the primary calendar. Use time bounds and an IANA time zone when the user explicitly requests them.", map[string]any{
			"calendar_id": calendarStringSchema(1024),
			"start_time":  map[string]any{"type": "string", "maxLength": 64, "description": "Start timestamp, local unless the user supplied an offset."},
			"end_time":    map[string]any{"type": "string", "maxLength": 64, "description": "End timestamp, in the same form as the start."},
			"time_zone":   calendarStringSchema(128),
		}),
	}
}

type calendarMCPCall struct {
	remote   string
	rows     string
	args     map[string]any
	pageSize int
}

func (a *GoogleCalendarMCPAdapter) compile(inv domain.Invocation) (calendarMCPCall, error) {
	var call calendarMCPCall
	if inv.Connection.Provider != a.Provider() || inv.Operation.Provider != a.Provider() ||
		inv.Operation.Capability != a.Capability() || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead || inv.Connection.Validate(inv.Principal.WorkspaceID, a.Capability()) != nil ||
		!oauth.HasGoogleCalendarMCPScopes(inv.Connection.Scopes) ||
		(inv.Principal.BoundConnectionID != "" && inv.Principal.BoundConnectionID != inv.Connection.ID) {
		return call, domain.ErrDenied
	}
	if len(inv.Connection.Config) > 0 {
		config, err := calendarJSON(inv.Connection.Config, workspaceMCPMaxRequest)
		if err != nil || len(config) != 0 {
			return call, domain.ErrInvalidArguments
		}
	}
	args, err := calendarJSON(inv.Arguments, workspaceMCPMaxRequest)
	if err != nil {
		return call, domain.ErrInvalidArguments
	}
	switch inv.Operation.Name {
	case calendarMCPListCalendars:
		call.remote, call.rows = "list_calendars", "calendars"
	case calendarMCPListEvents:
		call.remote, call.rows = "list_events", "events"
	default:
		return call, domain.ErrUnsupported
	}
	call.args, call.pageSize = map[string]any{}, 10
	for key, raw := range args {
		value, stringValue := raw.(string)
		switch key {
		case "connection_id":
			if !stringValue || value != inv.Connection.ID {
				return call, domain.ErrDenied
			}
		case "provider":
			if !stringValue || value != a.Provider() {
				return call, domain.ErrDenied
			}
		case "page_size":
			number, ok := raw.(json.Number)
			size, err := strconv.Atoi(string(number))
			if !ok || err != nil || size < 1 || size > 50 {
				return call, domain.ErrInvalidArguments
			}
			call.pageSize = size
		case "page_token":
			if !stringValue || !calendarOpaque(value, 4096) {
				return call, domain.ErrInvalidArguments
			}
			call.args["pageToken"] = value
		case "calendar_id":
			if call.rows != "events" || !stringValue || !calendarOpaque(value, 1024) {
				return call, domain.ErrInvalidArguments
			}
			call.args["calendarId"] = value
		case "start_time", "end_time", "time_zone":
			if call.rows != "events" || !stringValue || value == "" {
				return call, domain.ErrInvalidArguments
			}
		default:
			return call, domain.ErrInvalidArguments
		}
	}
	call.args["pageSize"] = call.pageSize
	if call.rows == "events" {
		if err := calendarMCPRange(args, call.args); err != nil {
			return call, err
		}
	}
	return call, nil
}

func calendarMCPRange(local, remote map[string]any) error {
	zone, _ := local["time_zone"].(string)
	location := time.UTC
	if zone != "" {
		if !calendarOpaque(zone, 128) || zone == "Local" {
			return domain.ErrInvalidArguments
		}
		var err error
		location, err = time.LoadLocation(zone)
		if err != nil {
			return domain.ErrInvalidArguments
		}
		remote["timeZone"] = zone
	}
	bounds := []struct{ key, wire string }{{"start_time", "startTime"}, {"end_time", "endTime"}}
	var times [2]time.Time
	var hasOffset [2]bool
	for i, bound := range bounds {
		raw, _ := local[bound.key].(string)
		if raw == "" {
			continue
		}
		parsed, err := calendarRFC3339(raw)
		hasOffset[i] = err == nil
		if hasOffset[i] {
			if zone != "" {
				return domain.ErrInvalidArguments
			}
		} else {
			wall, err := calendarRFC3339(raw + "Z")
			if err != nil {
				return domain.ErrInvalidArguments
			}
			parsed = time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), location)
		}
		times[i] = parsed
		remote[bound.wire] = raw
	}
	if local["start_time"] != nil && local["end_time"] != nil &&
		(hasOffset[0] != hasOffset[1] || !times[0].Before(times[1])) {
		return domain.ErrInvalidArguments
	}
	return nil
}

func (a *GoogleCalendarMCPAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := a.compile(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	for _, operation := range a.Operations() {
		if operation.Name == inv.Operation.Name {
			return operation.Preview, nil
		}
	}
	return domain.ActionPreview{}, domain.ErrUnsupported
}

func (a *GoogleCalendarMCPAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	call, err := a.compile(inv)
	if err != nil {
		return domain.Result{}, err
	}
	if !domain.ValidResourceID(inv.ID) {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := newWorkspaceMCPClient(GoogleCalendarMCPEndpoint, a.doer, inv.Credential)
	result, err := client.invoke(ctx, inv.ID, call.remote, call.args)
	if err != nil {
		return domain.Result{}, err
	}
	data, err := calendarMCPData(result, call)
	if err != nil {
		return domain.Result{}, client.failure("provider_operation_error")
	}
	return domain.Result{
		Data: data, ProviderID: client.providerID, ProviderStatus: client.status, Attempts: 1,
		RequestBytes: client.requestBytes, ResponseBytes: client.responseBytes,
		Metadata: map[string]string{"provider": a.Provider(), "protocol": "mcp", "remote_tool": call.remote},
	}, nil
}

var errCalendarMCPResult = errors.New("invalid Calendar MCP result")

func calendarMCPData(result map[string]any, call calendarMCPCall) (any, error) {
	raw, err := workspaceMCPData(result)
	page, ok := raw.(map[string]any)
	if err != nil || !ok {
		return nil, errCalendarMCPResult
	}
	rows := []map[string]any{}
	out := map[string]any{}
	for key, field := range page {
		switch key {
		case call.rows:
			items, ok := field.([]any)
			if !ok || len(items) > call.pageSize {
				return nil, errCalendarMCPResult
			}
			for _, item := range items {
				row, err := projectCalendarMCPRow(item, call.rows == "events")
				if err != nil {
					return nil, err
				}
				rows = append(rows, row)
			}
		case "nextPageToken":
			token, ok := field.(string)
			if !ok || (token != "" && !calendarOpaque(token, 4096)) {
				return nil, errCalendarMCPResult
			}
			if token != "" {
				out[key] = token
			}
		case "summary", "description", "timeZone", "accessRole", "updated":
			if _, ok := field.(string); !ok || call.rows != "events" {
				return nil, errCalendarMCPResult
			}
		case "defaultReminders":
			if _, ok := field.([]any); !ok || call.rows != "events" {
				return nil, errCalendarMCPResult
			}
		default:
			return nil, errCalendarMCPResult
		}
	}
	out[call.rows] = rows
	return out, nil
}

func projectCalendarMCPRow(raw any, event bool) (map[string]any, error) {
	row, ok := raw.(map[string]any)
	id, _ := row["id"].(string)
	if !ok || !calendarOpaque(id, 1024) {
		return nil, errCalendarMCPResult
	}
	out := map[string]any{"id": id}
	for name, raw := range row {
		switch name {
		case "summary":
			title, ok := raw.(string)
			if !ok || !calendarText(title, 2048, false) {
				return nil, errCalendarMCPResult
			}
			out[name] = title
		case "status":
			value, ok := raw.(string)
			if !ok || !event || (value != "confirmed" && value != "tentative" && value != "cancelled") {
				return nil, errCalendarMCPResult
			}
			out[name] = value
		case "timeZone":
			value, ok := raw.(string)
			if !ok || event || !calendarOpaque(value, 128) {
				return nil, errCalendarMCPResult
			}
			out[name] = value
		case "start", "end":
			if !event {
				return nil, errCalendarMCPResult
			}
			clean, err := projectCalendarMCPTime(raw)
			if err != nil {
				return nil, err
			}
			out[name] = clean
		}
	}
	return out, nil
}

func projectCalendarMCPTime(raw any) (map[string]string, error) {
	fields, ok := raw.(map[string]any)
	if !ok {
		return nil, errCalendarMCPResult
	}
	out := map[string]string{}
	for key, field := range fields {
		value, ok := field.(string)
		if !ok {
			return nil, errCalendarMCPResult
		}
		switch key {
		case "date":
			if _, err := time.Parse(time.DateOnly, value); err != nil {
				return nil, errCalendarMCPResult
			}
		case "dateTime":
			if _, err := calendarRFC3339(value); err != nil {
				return nil, errCalendarMCPResult
			}
		case "timeZone":
			if !calendarOpaque(value, 128) {
				return nil, errCalendarMCPResult
			}
		default:
			return nil, errCalendarMCPResult
		}
		out[key] = value
	}
	if (out["date"] == "") == (out["dateTime"] == "") {
		return nil, errCalendarMCPResult
	}
	return out, nil
}
