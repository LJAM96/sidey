package api

import (
	"net/http"
	"testing"
)

// The App ID list must be repeatable: a finished job, successful or not, must
// not be returned forever, while a queued one is still shared.
func TestAppIDsRequestRunsAgainAfterFinishing(t *testing.T) {
	truncate(t)
	request := func() string {
		t.Helper()
		res, body := doJSON(t, "POST", "/api/v1/admin/apple-app-ids", adminKey, map[string]any{
			"action": "list", "apple_id": "someone@example.com",
		})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("create: %d %v", res.StatusCode, body)
		}
		if body["state"] != "pending" {
			t.Fatalf("got a job in state %v, want pending", body["state"])
		}
		return body["job_id"].(string)
	}
	previous := request()
	if again := request(); again != previous {
		t.Fatal("a queued job must be shared, not duplicated")
	}
	for _, state := range []string{"failed", "completed", "dead"} {
		if _, err := pool.Exec(t.Context(), `UPDATE jobs SET state = $1 WHERE id = $2`, state, previous); err != nil {
			t.Fatal(err)
		}
		next := request()
		if next == previous {
			t.Fatalf("%s job was returned instead of a new one", state)
		}
		previous = next
	}
}
