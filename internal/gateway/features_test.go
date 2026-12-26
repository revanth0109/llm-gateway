package gateway_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/keystore"
)

func TestAdminKeysAndTeams(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Admin.Key = "admin-secret"
	})

	// Admin routes need the admin key.
	res, err := http.Get(h.srv.URL + "/admin/v1/keys")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("keys without admin key = %d, want 401", res.StatusCode)
	}

	admin := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer admin-secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := admin(http.MethodPost, "/admin/v1/teams", `{"name":"eng","budget_usd":10,"rate_limit_rpm":100}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create team status = %d", resp.StatusCode)
	}
	decode(t, resp)

	resp = admin(http.MethodPost, "/admin/v1/keys", `{"name":"team-key","team":"eng","allowed_routes":["*"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create key status = %d", resp.StatusCode)
	}
	created := decode(t, resp)
	value, _ := created["value"].(string)
	if !strings.HasPrefix(value, "sk-gw-") {
		t.Fatalf("created key value = %q", value)
	}

	// The stored key works for chat.
	chat := h.chat(t, value, simpleBody("fast"))
	if chat.StatusCode != http.StatusOK {
		t.Fatalf("stored key chat status = %d", chat.StatusCode)
	}
	decode(t, chat)

	// List keys shows metadata and the hash, never the plain text value.
	resp = admin(http.MethodGet, "/admin/v1/keys", "")
	listed := decode(t, resp)
	data, _ := listed["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("keys = %v", listed)
	}
	rec, _ := data[0].(map[string]any)
	if rec["name"] != "team-key" || rec["team"] != "eng" {
		t.Fatalf("stored key = %v", rec)
	}
	if _, ok := rec["value"]; ok {
		t.Fatalf("listed key exposes plain text value: %v", rec)
	}
	if hash, _ := rec["value_hash"].(string); hash != keystore.HashValue(value) {
		t.Fatalf("listed value_hash = %q, want %q", hash, keystore.HashValue(value))
	}

	// Delete the key; it no longer authenticates.
	resp = admin(http.MethodDelete, "/admin/v1/keys/team-key", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete key status = %d", resp.StatusCode)
	}
	chat2 := h.chat(t, value, simpleBody("fast"))
	chat2.Body.Close()
	if chat2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("deleted key chat status = %d, want 401", chat2.StatusCode)
	}
}

func TestEmbeddingsImagesAudio(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Models["mock-embed"] = config.ModelConfig{Provider: "mock", Model: "mock-embed", Kind: "embedding"}
		c.Models["mock-image"] = config.ModelConfig{Provider: "mock", Model: "mock-image", Kind: "image"}
		c.Models["mock-audio"] = config.ModelConfig{Provider: "mock", Model: "mock-audio", Kind: "audio"}
	})
	post := func(path, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := post("/v1/embeddings", `{"model":"mock-embed","input":["hello","world"]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("embeddings status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	data, _ := out["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("embedding count = %d", len(data))
	}
	first, _ := data[0].(map[string]any)
	if vec, _ := first["embedding"].([]any); len(vec) != 8 {
		t.Fatalf("embedding length = %d", len(vec))
	}

	resp = post("/v1/images/generations", `{"model":"mock-image","prompt":"a cat"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("images status = %d", resp.StatusCode)
	}
	img := decode(t, resp)
	if data, _ := img["data"].([]any); len(data) == 0 {
		t.Fatalf("images response = %v", img)
	}

	speech := post("/v1/audio/speech", `{"model":"mock-audio","input":"hello"}`)
	defer speech.Body.Close()
	audio, _ := io.ReadAll(speech.Body)
	if speech.StatusCode != http.StatusOK || string(audio) != "mock audio data" {
		t.Fatalf("speech status = %d body = %q", speech.StatusCode, audio)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", "mock-audio")
	fw, _ := mw.CreateFormFile("file", "a.wav")
	_, _ = fw.Write([]byte("RIFF"))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/audio/transcriptions", &buf)
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	tr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if tr.StatusCode != http.StatusOK {
		t.Fatalf("transcriptions status = %d", tr.StatusCode)
	}
	tout := decode(t, tr)
	if tout["text"] != "mock transcript" {
		t.Fatalf("transcription = %v", tout)
	}
}

func TestGeminiDropIn(t *testing.T) {
	h := newHarness(t, nil)
	body := `{"contents":[{"role":"user","parts":[{"text":"hello gemini"}]}],"generationConfig":{"maxOutputTokens":64}}`

	req2, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/genai/v1beta/models/fast:generateContent", strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("x-goog-api-key", testKey)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("genai with header key status = %d", resp2.StatusCode)
	}
	out2 := decode(t, resp2)
	cands, _ := out2["candidates"].([]any)
	if len(cands) == 0 {
		t.Fatalf("no candidates: %v", out2)
	}
	cand, _ := cands[0].(map[string]any)
	content, _ := cand["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	part, _ := parts[0].(map[string]any)
	if text, _ := part["text"].(string); !strings.Contains(text, "pong") {
		t.Fatalf("text = %v", part["text"])
	}
	if _, ok := out2["usageMetadata"]; !ok {
		t.Fatalf("missing usageMetadata: %v", out2)
	}

	// Streaming drop-in.
	streamBody := `{"contents":[{"role":"user","parts":[{"text":"stream gemini"}]}],"generationConfig":{"maxOutputTokens":64}}`
	req3, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/genai/v1beta/models/fast:streamGenerateContent", strings.NewReader(streamBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("x-goog-api-key", testKey)
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("genai stream status = %d", resp3.StatusCode)
	}
	raw, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	s := string(raw)
	for _, want := range []string{`"candidates"`, `pong`, `"usageMetadata"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("genai stream missing %q: %q", want, s)
		}
	}
}
