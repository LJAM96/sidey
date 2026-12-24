package api

import (
	"net/http"
	"testing"
)

// Connecting an account must actually sign in, and show how that went.
func TestConnectingAnAccountSignsIn(t *testing.T) {
	t.Setenv("SIDEY_SIGNER_CREDENTIAL_DIR", t.TempDir())
	truncate(t)
	agentID, key := enrolAgent(t, "signer")
	if _, err := pool.Exec(t.Context(), `UPDATE agents SET role = 'signing_worker' WHERE id = $1`, agentID); err != nil {
		t.Fatal(err)
	}
	const email = "someone@example.com"
	connectAndFinish := func(update map[string]any) {
		t.Helper()
		res, body := doJSON(t, "POST", "/api/v1/admin/apple-accounts/credentials", adminKey, map[string]any{
			"apple_id": email, "apple_password": "secret",
		})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("connect: %d %v", res.StatusCode, body)
		}
		jobID, _ := body["job_id"].(string)
		_, body = doJSON(t, "POST", "/api/v1/jobs/claim", key, map[string]any{"limit": 1})
		claimed, _ := body["jobs"].([]any)
		if len(claimed) != 1 || claimed[0].(map[string]any)["id"] != jobID {
			t.Fatalf("connecting did not queue a sign-in: %v", body)
		}
		for _, u := range []map[string]any{{"state": "in_progress"}, update} {
			if res, body := doJSON(t, "POST", "/api/v1/jobs/"+jobID+"/status", key, u); res.StatusCode != http.StatusOK {
				t.Fatalf("status: %d %v", res.StatusCode, body)
			}
		}
	}
	account := func() (state string, apps, failures int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `
			SELECT auth_state, registered_app_id_count, failure_count FROM apple_accounts WHERE label = $1`,
			email).Scan(&state, &apps, &failures); err != nil {
			t.Fatal(err)
		}
		return
	}

	connectAndFinish(map[string]any{"state": "failed", "error_category": "auth", "error_details": "no code"})
	if state, _, failures := account(); state != "sign_in_failed" || failures != 1 {
		t.Fatalf("after failure: %s, %d failures", state, failures)
	}
	_, body := doJSON(t, "GET", "/api/v1/dashboard/accounts", adminKey, nil)
	if row := body["rows"].([]any)[0].(map[string]any); row["last_error"] != "no code" {
		t.Fatalf("the reason is not shown: %v", row)
	}

	connectAndFinish(map[string]any{"state": "completed", "result": map[string]any{
		"mode": "list", "app_ids": []any{map[string]any{"identifier": "a"}, map[string]any{"identifier": "b"}},
		"max_quantity": 10, "available_quantity": 8,
	}})
	if state, apps, failures := account(); state != "authenticated" || apps != 2 || failures != 0 {
		t.Fatalf("after success: %s, %d apps, %d failures", state, apps, failures)
	}
}
