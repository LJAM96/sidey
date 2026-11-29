package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

const signingPromptTTL = 3 * time.Minute

type signingPrompt struct {
	JobID     string        `json:"job_id"`
	ID        string        `json:"id"`
	Method    string        `json:"method"`
	Numbers   []promptPhone `json:"numbers"`
	ExpiresAt time.Time     `json:"expires_at"`
}

type promptPhone struct {
	ID            uint32 `json:"id"`
	LastTwoDigits string `json:"last_two_digits"`
}

func signingPromptRoot() string {
	if dir := os.Getenv("SIDEY_SIGNING_PROMPT_DIR"); dir != "" {
		return dir
	}
	return "/run/sidey/apple-prompts"
}

func readSigningPrompt(jobID, id string) (signingPrompt, string, bool) {
	job, jobErr := uuid.Parse(jobID)
	prompt, promptErr := uuid.Parse(id)
	if jobErr != nil || promptErr != nil || job.String() != jobID || prompt.String() != id {
		return signingPrompt{}, "", false
	}
	dir := filepath.Join(signingPromptRoot(), jobID, id)
	path := filepath.Join(dir, "prompt.json")
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) >= signingPromptTTL {
		return signingPrompt{}, "", false
	}
	data, err := os.ReadFile(path)
	var details signingPrompt
	if err != nil || json.Unmarshal(data, &details) != nil {
		return signingPrompt{}, "", false
	}
	details.JobID, details.ID = jobID, id
	details.ExpiresAt = info.ModTime().Add(signingPromptTTL)
	return details, dir, true
}

func (s *Server) handleListSigningPrompts(w http.ResponseWriter, _ *http.Request) {
	jobDirs, _ := os.ReadDir(signingPromptRoot())
	prompts := []signingPrompt{}
	for _, job := range jobDirs {
		if !job.IsDir() {
			continue
		}
		promptDirs, _ := os.ReadDir(filepath.Join(signingPromptRoot(), job.Name()))
		for _, entry := range promptDirs {
			if prompt, dir, ok := readSigningPrompt(job.Name(), entry.Name()); ok {
				if _, err := os.Stat(filepath.Join(dir, "answer")); os.IsNotExist(err) {
					prompts = append(prompts, prompt)
				}
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"prompts": prompts})
}

func (s *Server) handleSubmit2FACode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		JobID    string `json:"job_id"`
		PromptID string `json:"prompt_id"`
		Answer   string `json:"two_factor_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prompt, dir, ok := readSigningPrompt(req.JobID, req.PromptID)
	if !ok {
		s.writeError(w, http.StatusConflict, "Apple verification prompt expired or closed")
		return
	}
	if !validPromptAnswer(prompt, req.Answer) {
		s.writeError(w, http.StatusBadRequest, "select a verification method or enter Apple's six-digit code")
		return
	}
	file, err := os.CreateTemp(dir, "response-")
	if err != nil {
		s.writeError(w, http.StatusConflict, "Apple verification prompt closed")
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(req.Answer)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		s.writeError(w, http.StatusInternalServerError, "could not save verification response")
		return
	}
	if err := os.Link(file.Name(), filepath.Join(dir, "answer")); err != nil {
		s.writeError(w, http.StatusConflict, "Apple verification prompt already answered or closed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func validPromptAnswer(prompt signingPrompt, answer string) bool {
	if answer == "cancel" || answer == "d" || (answer == "r" && prompt.Method != "choose_method") {
		return true
	}
	if len(answer) == 6 {
		digits := true
		for _, b := range []byte(answer) {
			digits = digits && b >= '0' && b <= '9'
		}
		if digits && prompt.Method != "choose_method" {
			return true
		}
	}
	for _, phone := range prompt.Numbers {
		if answer == fmt.Sprintf("p%d", phone.ID) {
			return true
		}
	}
	return false
}
