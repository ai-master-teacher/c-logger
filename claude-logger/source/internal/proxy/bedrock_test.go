package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureThroughProxy POSTs reqBody to path through a proxy in front of a
// fake upstream and returns the formatted.json document of the capture.
func captureThroughProxy(t *testing.T, path, reqBody string, headers map[string]string) FormattedCapture {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"role":"assistant","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}`))
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	req, err := http.NewRequest(http.MethodPost, proxySrv.URL+path, strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	// The capture is finalised when the handler returns; closing the server
	// waits for that.
	proxySrv.Close()

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}
	data, err := os.ReadFile(filepath.Join(dirs[0], "formatted.json"))
	if err != nil {
		t.Fatalf("failed to read formatted.json: %v", err)
	}
	var doc FormattedCapture
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("formatted.json did not parse: %v", err)
	}
	return doc
}

func TestProxy_BodyModelWinsOverBedrockPath(t *testing.T) {
	doc := captureThroughProxy(t, "/model/eu.anthropic.claude-x/invoke", `{"model":"claude-from-body"}`, nil)
	if doc.Meta.Model != "claude-from-body" {
		t.Errorf("Meta.Model = %q, want claude-from-body", doc.Meta.Model)
	}
}

func TestProxy_LeavesModelEmptyForNonBedrockPath(t *testing.T) {
	for _, path := range []string{
		"/v1/messages",
		"/model/eu.anthropic.claude-x",
		"/model//invoke",
		"/model/eu.anthropic.claude-x/invoke/extra",
		"/v1/model/eu.anthropic.claude-x/invoke",
	} {
		t.Run(path, func(t *testing.T) {
			doc := captureThroughProxy(t, path, `{"messages":[]}`, nil)
			if doc.Meta.Model != "" {
				t.Errorf("Meta.Model = %q, want empty", doc.Meta.Model)
			}
		})
	}
}

func TestProxy_ShowsBedrockBodyFieldsInParams(t *testing.T) {
	const reqBody = `{"anthropic_version":"bedrock-2023-05-31","anthropic_beta":["context-1m-2025-08-07"],"messages":[]}`
	doc := captureThroughProxy(t, "/model/eu.anthropic.claude-x/invoke", reqBody, nil)

	var version string
	if err := json.Unmarshal(doc.Params["anthropic_version"], &version); err != nil || version != "bedrock-2023-05-31" {
		t.Errorf("Params[anthropic_version] = %s, want \"bedrock-2023-05-31\"", doc.Params["anthropic_version"])
	}
	var betas []string
	if err := json.Unmarshal(doc.Params["anthropic_beta"], &betas); err != nil || len(betas) != 1 || betas[0] != "context-1m-2025-08-07" {
		t.Errorf("Params[anthropic_beta] = %s, want [\"context-1m-2025-08-07\"]", doc.Params["anthropic_beta"])
	}
}

func TestProxy_TakesModelFromBedrockPath(t *testing.T) {
	cases := []struct {
		name string
		path string
		want string
	}{
		{
			name: "inference profile, streaming",
			path: "/model/eu.anthropic.claude-sonnet-4-5-20250929-v1%3A0/invoke-with-response-stream",
			want: "eu.anthropic.claude-sonnet-4-5-20250929-v1:0",
		},
		{
			name: "non-streaming, unencoded colon",
			path: "/model/anthropic.claude-3-haiku-20240307-v1:0/invoke",
			want: "anthropic.claude-3-haiku-20240307-v1:0",
		},
		{
			name: "ARN with encoded slash",
			path: "/model/arn%3Aaws%3Abedrock%3Aeu-west-1%3A123456789012%3Ainference-profile%2Feu.anthropic.claude-x/invoke",
			want: "arn:aws:bedrock:eu-west-1:123456789012:inference-profile/eu.anthropic.claude-x",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := captureThroughProxy(t, tc.path, `{"messages":[{"role":"user","content":"hi"}]}`, nil)
			if doc.Meta.Model != tc.want {
				t.Errorf("Meta.Model = %q, want %q", doc.Meta.Model, tc.want)
			}
		})
	}
}
