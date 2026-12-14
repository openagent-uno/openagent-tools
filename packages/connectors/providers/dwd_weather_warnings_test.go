package providers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const dwdRegionFixture = `{"type":"FeatureCollection","features":[{"type":"Feature","geometry":null,"properties":{"WARNCELLID":813073088,"NAME":"Stadt Stralsund"}}],"numberMatched":1,"numberReturned":1,"timeStamp":"2026-12-14T02:30:00Z"}`
const dwdAlertsFixture = `{"type":"FeatureCollection","features":[{"type":"Feature","geometry":null,"properties":{"WARNCELLID":813073088,"IDENTIFIER":"fixture-alert","HEADLINE":"Amtliche WARNUNG vor FROST","EVENT":"FROST","ONSET":"2026-12-14T00:00:00Z","EXPIRES":"2026-12-14T11:00:00Z","SEVERITY":"Minor","URGENCY":"Immediate","STATUS":"Actual","MSGTYPE":"Alert","DESCRIPTION":"fixture extra"}}],"numberMatched":1,"numberReturned":1,"timeStamp":"2026-12-14T02:30:00Z"}`
const dwdEmptyFixture = `{"type":"FeatureCollection","features":[],"numberMatched":0,"numberReturned":0,"timeStamp":"2026-12-14T02:30:00Z"}`

func dwdFixtureInvocation(t *testing.T, adapter *dwdWeatherWarningsAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{ID: "fixture-invocation", Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-connection", WorkspaceID: "fixture-workspace", Capability: domain.Files,
			Provider: DWDWeatherWarningsProvider, Enabled: true},
		Credential: credential, Operation: adapter.Operations()[0], Arguments: json.RawMessage(`{"warncell_id":"813073088"}`)}
}

func TestDWDWeatherWarningsOnlyReadTheVerifiedMunicipality(t *testing.T) {
	for _, tc := range []struct {
		name, region, alerts string
		count, calls         int
		failure              error
	}{
		{name: "matching", region: dwdRegionFixture, alerts: dwdAlertsFixture, count: 1, calls: 2},
		{name: "known without warnings", region: dwdRegionFixture, alerts: dwdEmptyFixture, calls: 2},
		{name: "unknown cell", region: dwdEmptyFixture, calls: 1, failure: domain.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			adapter := newDWDWeatherWarningsAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "maps.dwd.de" ||
					req.URL.Path != dwdWFSPath || req.Body != nil || req.Header.Get("Authorization") != "" ||
					req.Header.Get("Cookie") != "" || req.URL.Query().Get("CQL_FILTER") != "WARNCELLID=813073088" {
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
				}
				calls++
				switch calls {
				case 1:
					if req.URL.Query().Get("typeNames") == dwdMunicipalityLayer && req.URL.Query().Get("count") == "2" &&
						req.URL.Query().Get("propertyName") == "WARNCELLID,NAME" {
						return jsonResponse(http.StatusOK, tc.region, nil), nil
					}
				case 2:
					if req.URL.Query().Get("typeNames") == dwdWarningsLayer && req.URL.Query().Get("count") == "20" &&
						req.URL.Query().Get("propertyName") == dwdWarningProperties && tc.alerts != "" {
						return jsonResponse(http.StatusOK, tc.alerts, nil), nil
					}
				}
				t.Fatalf("unexpected request sequence or properties: %s", req.URL)
				return nil, nil
			}))
			result, err := adapter.Invoke(t.Context(), dwdFixtureInvocation(t, adapter))
			if !errors.Is(err, tc.failure) || calls != tc.calls {
				t.Fatalf("unexpected outcome: %v, %d requests", err, calls)
			}
			if err != nil {
				return
			}
			data, ok := result.Data.(dwdWarningsReport)
			if !ok || data.Municipality != "Stadt Stralsund" || data.Warnings == nil || len(data.Warnings) != tc.count ||
				!strings.Contains(data.Attribution, "Deutscher Wetterdienst") || data.LicenseURL != "https://creativecommons.org/licenses/by/4.0/" ||
				result.ResponseBytes != int64(len(tc.region)+len(tc.alerts)) {
				t.Fatalf("unexpected typed report: %+v", result)
			}
			encoded, _ := json.Marshal(data)
			if strings.Contains(string(encoded), "geometry") || strings.Contains(string(encoded), "fixture extra") {
				t.Fatal("unprojected data exposed in the report")
			}
		})
	}
}

func TestDWDWeatherWarningsRejectsUnboundInputsAndMismatchedData(t *testing.T) {
	adapter := newDWDWeatherWarningsAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input reached DWD")
		return nil, nil
	}))
	for _, input := range []string{
		`{"warncell_id":"813073088 OR 1=1"}`, `{"warncell_id":813073088}`,
		`{"warncell_id":"813073088","warncell_id":"813073089"}`,
		`{"warncell_id":"813073088","origin":"https://fixture.invalid"}`,
	} {
		invoke := dwdFixtureInvocation(t, adapter)
		invoke.Arguments = json.RawMessage(input)
		if _, err := adapter.Invoke(t.Context(), invoke); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Fatalf("invalid input accepted: %v", err)
		}
	}
	invoke := dwdFixtureInvocation(t, adapter)
	invoke.Credential = domain.Credential{}
	if _, err := adapter.Invoke(t.Context(), invoke); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("unbound credential accepted: %v", err)
	}

	for _, changed := range []string{
		strings.Replace(dwdAlertsFixture, "813073088", "813073089", 1),
		strings.Replace(dwdAlertsFixture, `"numberMatched":1`, `"numberMatched":21`, 1),
		strings.Replace(dwdAlertsFixture, `"WARNCELLID":813073088`, `"WARNCELLID":813073088,"WARNCELLID":813073088`, 1),
	} {
		if _, ok := dwdDecodeFeatures([]byte(changed), "813073088", dwdMaxWarnings); ok {
			t.Fatal("cross-cell, truncated or ambiguous warnings were accepted")
		}
	}
}
