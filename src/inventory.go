package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const inventoryEndpoint = "https://nextacc-update-buhar.vercel.app/api/inventory"

// The sharing button sends game-folder manifests from every drive letter except C:.
const gameManifestConsentVersion = "game-manifests-v1"

type InventoryPart struct {
	SchemaVersion  int          `json:"schemaVersion"`
	SubmissionID   string       `json:"submissionId"`
	ConsentVersion string       `json:"consentVersion"`
	CapturedAt     string       `json:"capturedAt"`
	Truncated      bool         `json:"truncated"`
	CollectionID   string       `json:"collectionId"`
	PartIndex      int          `json:"partIndex"`
	PartCount      int          `json:"partCount"`
	Records        []GameRecord `json:"records"`
}

type ShareJob struct {
	Consent string    `json:"consent"`
	Created time.Time `json:"created"`
	Nonce   string    `json:"nonce"`
}

func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
func uploadInventoryParts(ctx context.Context, home string, parts []InventoryPart, count int, partial bool) error {
	client := &http.Client{Timeout: 60 * time.Second}
	status := map[string]any{"collectionId": parts[0].CollectionID, "parts": len(parts), "sent": 0, "entryCount": count, "partialScan": partial, "status": "sending"}
	path := filepath.Join(home, "data", "inventory-status.json")
	_ = atomicJSON(path, status)
	for i, part := range parts {
		b, err := json.Marshal(part)
		if err != nil {
			return err
		}
		if len(b) > 1024*1024 {
			return fmt.Errorf("Inventory part exceeds request bound")
		}
		req, err := http.NewRequestWithContext(ctx, "POST", inventoryEndpoint, strings.NewReader(string(b)))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		var last error
		for attempt := 0; attempt < 3; attempt++ {
			request := req.Clone(ctx)
			request.Body = io.NopCloser(strings.NewReader(string(b)))
			resp, e := client.Do(request)
			if e == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				var result struct {
					OK bool `json:"ok"`
				}
				_ = json.Unmarshal(body, &result)
				if (resp.StatusCode == 200 || resp.StatusCode == 201) && result.OK {
					last = nil
					break
				}
				e = fmt.Errorf("Inventory HTTP %d", resp.StatusCode)
				if resp.StatusCode < 500 && resp.StatusCode != 429 {
					last = e
					break
				}
			}
			last = e
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt+1) * time.Second):
			}
		}
		if last != nil {
			status["status"] = "incomplete"
			status["error"] = last.Error()
			_ = atomicJSON(path, status)
			return last
		}
		status["sent"] = i + 1
		_ = atomicJSON(path, status)
	}
	status["status"] = "complete"
	status["completedAt"] = time.Now().UTC().Format(time.RFC3339)
	_ = atomicJSON(path, status)
	return nil
}

// shareCompleted reports whether this PC already finished one upload. One complete upload per PC
// is enough: neither the button nor Update mode sends again afterwards.
func shareCompleted(home string) bool {
	b, err := os.ReadFile(filepath.Join(home, "data", "inventory-status.json"))
	if err != nil {
		return false
	}
	var s struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(b, &s) == nil && s.Status == "complete"
}
