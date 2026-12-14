package providers

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	DWDWeatherWarningsProvider = "dwd-weather-warnings"
	DWDWeatherWarningsRead     = "files.dwd_weather_warnings.warnings.list"
	dwdWFSOrigin               = "https://maps.dwd.de"
	dwdWFSPath                 = "/geoserver/dwd/ows"
	dwdMunicipalityLayer       = "dwd:Warngebiete_Gemeinden"
	dwdWarningsLayer           = "dwd:Warnungen_Gemeinden"
	dwdWarncellPattern         = "^[0-9]{9}$"
	dwdWarningProperties       = "WARNCELLID,IDENTIFIER,HEADLINE,EVENT,ONSET,EXPIRES,SEVERITY,URGENCY,STATUS,MSGTYPE"
	dwdMaxBody                 = 64 << 10
	dwdMaxWarnings             = 20
	dwdSummary                 = "Read official DWD weather warnings for one public German municipal warncell ID."
)

var dwdWarncellID = regexp.MustCompile(dwdWarncellPattern)

type dwdWeatherWarningsAdapter struct{ doer HTTPDoer }

func newDWDWeatherWarningsAdapter(doer HTTPDoer) *dwdWeatherWarningsAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &dwdWeatherWarningsAdapter{doer: doer}
}

func (*dwdWeatherWarningsAdapter) Provider() string              { return DWDWeatherWarningsProvider }
func (*dwdWeatherWarningsAdapter) Capability() domain.Capability { return domain.Files }
func (*dwdWeatherWarningsAdapter) CredentialFree()               {}

func (*dwdWeatherWarningsAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: DWDWeatherWarningsRead, Description: dwdSummary, Provider: DWDWeatherWarningsProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"warncell_id":{"type":"string","pattern":"` + dwdWarncellPattern + `"}},"required":["warncell_id"],"additionalProperties":false}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: dwdWFSPath, Summary: dwdSummary},
	}}
}

func dwdWarncell(inv domain.Invocation) (string, error) {
	if inv.Operation.Name != DWDWeatherWarningsRead || inv.Operation.Provider != DWDWeatherWarningsProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead || inv.Connection.Provider != DWDWeatherWarningsProvider ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil || len(inv.Connection.Scopes) != 0 {
		return "", domain.ErrDenied
	}
	if len(inv.Connection.Config) != 0 {
		config, err := decodeUniqueMCPJSON(inv.Connection.Config, 1024)
		if fields, ok := config.(map[string]any); err != nil || !ok || len(fields) != 0 {
			return "", domain.ErrInvalidArguments
		}
	}
	value, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	args, _ := value.(map[string]any)
	cell, _ := args["warncell_id"].(string)
	if err != nil || len(args) != 1 || !dwdWarncellID.MatchString(cell) {
		return "", domain.ErrInvalidArguments
	}
	return cell, nil
}

func (*dwdWeatherWarningsAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := dwdWarncell(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: dwdWFSPath, Summary: dwdSummary}, nil
}

func (a *dwdWeatherWarningsAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	cell, err := dwdWarncell(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	region, bytes, err := a.features(ctx, dwdFeatureURL(dwdMunicipalityLayer, cell, 2, "WARNCELLID,NAME"), cell, 2)
	if err != nil {
		return domain.Result{}, err
	}
	if len(region.properties) == 0 {
		return domain.Result{}, domain.ErrNotFound
	}
	if len(region.properties) != 1 {
		return domain.Result{}, dwdInvalidResponse(bytes)
	}
	name := dwdText(region.properties[0], "NAME", 160)
	if name == "" {
		return domain.Result{}, dwdInvalidResponse(bytes)
	}

	source := dwdFeatureURL(dwdWarningsLayer, cell, dwdMaxWarnings, dwdWarningProperties)
	alerts, moreBytes, err := a.features(ctx, source, cell, dwdMaxWarnings)
	if err != nil {
		return domain.Result{}, err
	}
	bytes += moreBytes
	warnings, ok := dwdProjectWarnings(alerts)
	if !ok {
		return domain.Result{}, dwdInvalidResponse(bytes)
	}
	data := dwdWarningsReport{WarncellID: cell, Municipality: name, AsOf: alerts.asOf.UTC(), Warnings: warnings,
		SourceURL: source, Attribution: "Weather warning data: © Deutscher Wetterdienst (DWD). Selected fields.",
		LicenseURL: "https://creativecommons.org/licenses/by/4.0/"}
	return domain.Result{Data: data, ProviderStatus: http.StatusOK, Attempts: 1, ResponseBytes: int64(bytes)}, nil
}

func dwdFeatureURL(layer, cell string, count int, fields string) string {
	query := url.Values{
		"service": {"WFS"}, "version": {"2.0.0"}, "request": {"GetFeature"},
		"typeNames": {layer}, "outputFormat": {"application/json"}, "count": {strconv.Itoa(count)},
		"CQL_FILTER": {"WARNCELLID=" + cell}, "propertyName": {fields},
	}
	return dwdWFSOrigin + dwdWFSPath + "?" + query.Encode()
}

type dwdFeatureCollection struct {
	asOf       time.Time
	properties []map[string]any
}

func (a *dwdWeatherWarningsAdapter) features(ctx context.Context, source, cell string, maxFeatures int) (dwdFeatureCollection, int, error) {
	fail := &domain.ProviderError{Attempts: 1}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return dwdFeatureCollection{}, 0, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OpenAgent-Connector/1.0 (https://github.com/openagent-uno/openagent-tools)")
	resp, err := a.doer.Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		if ctx.Err() != nil {
			return dwdFeatureCollection{}, 0, ctx.Err()
		}
		fail.Kind = "network_error"
		return dwdFeatureCollection{}, 0, fail
	}
	defer resp.Body.Close()
	fail.StatusCode = resp.StatusCode
	if resp.StatusCode == http.StatusTooManyRequests {
		fail.Kind = "rate_limited"
		return dwdFeatureCollection{}, 0, fail
	}
	if resp.StatusCode != http.StatusOK {
		fail.Kind = "provider_error"
		return dwdFeatureCollection{}, 0, fail
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (media != "application/json" && media != "application/geo+json") {
		return dwdFeatureCollection{}, 0, dwdInvalidResponse(0)
	}
	raw, tooLarge, err := readBounded(resp.Body, dwdMaxBody)
	if err != nil || tooLarge {
		return dwdFeatureCollection{}, 0, dwdInvalidResponse(len(raw))
	}
	collection, ok := dwdDecodeFeatures(raw, cell, maxFeatures)
	if !ok {
		return dwdFeatureCollection{}, 0, dwdInvalidResponse(len(raw))
	}
	return collection, len(raw), nil
}

func dwdInvalidResponse(bytes int) error {
	return &domain.ProviderError{Kind: "invalid_response", StatusCode: http.StatusOK, Attempts: 1, ResponseBytes: int64(bytes)}
}

func dwdDecodeFeatures(raw []byte, cell string, maximum int) (dwdFeatureCollection, bool) {
	value, err := decodeUniqueMCPJSON(raw, dwdMaxBody)
	object, _ := value.(map[string]any)
	features, _ := object["features"].([]any)
	kind, _ := object["type"].(string)
	matched, _ := object["numberMatched"].(json.Number)
	returned, _ := object["numberReturned"].(json.Number)
	stamp, _ := object["timeStamp"].(string)
	at, timeErr := time.Parse(time.RFC3339, stamp)
	count, matchesErr := matched.Int64()
	total, returnedErr := returned.Int64()
	if err != nil || kind != "FeatureCollection" || features == nil || len(features) > maximum ||
		matchesErr != nil || returnedErr != nil || count != total || total != int64(len(features)) || timeErr != nil {
		return dwdFeatureCollection{}, false
	}
	out := dwdFeatureCollection{asOf: at, properties: make([]map[string]any, 0, len(features))}
	for _, value := range features {
		feature, _ := value.(map[string]any)
		properties, _ := feature["properties"].(map[string]any)
		found, _ := properties["WARNCELLID"].(json.Number)
		kind, _ := feature["type"].(string)
		if kind != "Feature" || found.String() != cell {
			return dwdFeatureCollection{}, false
		}
		out.properties = append(out.properties, properties)
	}
	return out, true
}

type dwdWarningsReport struct {
	WarncellID   string       `json:"warncell_id"`
	Municipality string       `json:"municipality"`
	AsOf         time.Time    `json:"as_of"`
	SourceURL    string       `json:"source_url"`
	Attribution  string       `json:"attribution"`
	LicenseURL   string       `json:"license_url"`
	Warnings     []dwdWarning `json:"warnings"`
}

type dwdWarning struct {
	ID       string    `json:"id"`
	Event    string    `json:"event"`
	Headline string    `json:"headline"`
	Urgency  string    `json:"urgency"`
	Severity string    `json:"severity"`
	Onset    time.Time `json:"onset"`
	Expires  time.Time `json:"expires"`
}

func dwdProjectWarnings(collection dwdFeatureCollection) ([]dwdWarning, bool) {
	warnings := make([]dwdWarning, 0, len(collection.properties))
	seen := make(map[string]bool, len(collection.properties))
	for _, properties := range collection.properties {
		status, _ := properties["STATUS"].(string)
		message, _ := properties["MSGTYPE"].(string)
		if status != "Actual" || (message != "Alert" && message != "Update") {
			return nil, false
		}
		onset, onsetErr := time.Parse(time.RFC3339, dwdText(properties, "ONSET", 64))
		expires, expiresErr := time.Parse(time.RFC3339, dwdText(properties, "EXPIRES", 64))
		item := dwdWarning{ID: dwdText(properties, "IDENTIFIER", 160), Event: dwdText(properties, "EVENT", 160),
			Headline: dwdText(properties, "HEADLINE", 300), Urgency: dwdText(properties, "URGENCY", 24),
			Severity: dwdText(properties, "SEVERITY", 24), Onset: onset.UTC(), Expires: expires.UTC()}
		if onsetErr != nil || expiresErr != nil || !expires.After(onset) || item.ID == "" || seen[item.ID] ||
			item.Event == "" || item.Headline == "" || item.Urgency == "" || item.Severity == "" {
			return nil, false
		}
		seen[item.ID] = true
		if expires.After(collection.asOf) {
			warnings = append(warnings, item)
		}
	}
	return warnings, true
}

func dwdText(properties map[string]any, key string, limit int) string {
	value, _ := properties[key].(string)
	if value == "" || len(value) > limit || strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}
	return value
}
