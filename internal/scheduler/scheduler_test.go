package scheduler

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestRefreshParamsCarriesPlatformAndTvosTarget locks in the dispatch
// contract: scheduled/Guard refresh params must name the platform (the
// device service defaults a missing platform to ios) and, for tvOS, the
// paired network target. See TestSchedulerDispatchesTvosRefreshWithPlatformAndTarget
// in internal/api for the end-to-end (database) version.
func TestRefreshParamsCarriesPlatformAndTvosTarget(t *testing.T) {
	d := dueDeployment{
		ID:               uuid.New(),
		Udid:             "TV-1",
		ExpiryAt:         time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		SourceArtifactID: uuid.NewString(),
		SignedArtifactID: uuid.NewString(),
		AccountID:        uuid.NewString(),
		Platform:         "tvos",
		DeviceIP:         "100.64.1.50",
		DevicePort:       49152,
		DeviceIdentifier: "pairing-1",
	}
	raw, err := refreshParams(d)
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if params["platform"] != "tvos" {
		t.Fatalf("platform = %v, want tvos", params["platform"])
	}
	if params["device_ip"] != "100.64.1.50" || params["device_identifier"] != "pairing-1" {
		t.Fatalf("tvOS target missing: %v", params)
	}
	if port, ok := params["device_port"].(float64); !ok || int(port) != 49152 {
		t.Fatalf("device_port = %v, want 49152", params["device_port"])
	}
	if params["device_udid"] != "TV-1" || params["udid"] != "TV-1" {
		t.Fatalf("udid fields wrong: %v", params)
	}
}

func TestRefreshParamsIosOmitsTvosTarget(t *testing.T) {
	d := dueDeployment{
		ID:               uuid.New(),
		Udid:             "PHONE-1",
		ExpiryAt:         time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		SourceArtifactID: uuid.NewString(),
		Platform:         "ios",
	}
	raw, err := refreshParams(d)
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if params["platform"] != "ios" {
		t.Fatalf("platform = %v, want ios", params["platform"])
	}
	for _, key := range []string{"device_ip", "device_port", "device_identifier"} {
		if _, present := params[key]; present {
			t.Fatalf("ios params must not carry %s: %v", key, params)
		}
	}
}

func TestRefreshParamsEmptyPlatformDefaultsIos(t *testing.T) {
	d := dueDeployment{ID: uuid.New(), Udid: "X", ExpiryAt: time.Now(), SourceArtifactID: uuid.NewString()}
	raw, err := refreshParams(d)
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if params["platform"] != "ios" {
		t.Fatalf("platform = %v, want ios default", params["platform"])
	}
}
