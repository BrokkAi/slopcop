package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReviewOverrideRoutes(t *testing.T) {
	type seen struct {
		method, path, query, workspace, authorization, body string
	}
	var requests []seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("SlopCop-Workspace"), r.Header.Get("Authorization"), string(body)})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"sharing":"on","repository":{"fullName":"o/r"},"overrides":[{"key":"rv-0123456789ab","finding":{"path":"a.go","startLine":3,"endLine":4,"title":"t"},"reason":"why","lineFingerprints":["0a1b2c3d"],"createdAt":"2026-12-07T10:00:00Z","createdBy":null,"actor":{"kind":"agent","harness":"codex"}}],"undone":[{"key":"rv-00000000000a","undoneAt":"2026-12-07T11:00:00Z","undoneBy":{"username":"ada","displayName":"Ada"}}]}`))
		case r.URL.Path == "/v1/review-overrides/undo":
			_, _ = w.Write([]byte(`{"status":"not_shared"}`))
		case r.Header.Get("SlopCop-Workspace") == "refuse":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"code":"invalid_request","message":"no"}`))
		default:
			_, _ = w.Write([]byte(`{"status":"updated","override":{"key":"rv-0123456789ab","reason":"why"}}`))
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "token", "slopcop/test", 0)
	if err != nil {
		t.Fatal(err)
	}
	client.Workspace = "ws-1"
	ctx := context.Background()

	list, err := client.ListReviewOverrides(ctx, "https://github.com/o/r")
	if err != nil || list.Sharing != ReviewOverrideSharingOn || len(list.Overrides) != 1 || list.Overrides[0].CreatedBy != nil ||
		list.Overrides[0].Actor.Harness != "codex" || list.Overrides[0].Finding.StartLine != 3 || len(list.Undone) != 1 || list.Undone[0].UndoneBy.DisplayName != "Ada" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	request := ShareReviewOverrideRequest{
		RepoURL: "https://github.com/o/r", Key: "rv-0123456789ab",
		Finding: ReviewOverrideFinding{Path: "a.go", StartLine: 3, EndLine: 4, Title: "t"},
		Reason:  "why", LineFingerprints: []string{}, CLIVersion: "test", Actor: ReviewOverrideActor{Kind: ReviewOverrideActorPerson},
	}
	shared, err := client.ShareReviewOverride(ctx, request)
	if err != nil || shared.Status != ReviewOverrideUpdated || shared.Override == nil || shared.Override.Key != request.Key {
		t.Fatalf("share = %+v, %v", shared, err)
	}
	status, err := client.UndoReviewOverride(ctx, UndoReviewOverrideRequest{RepoURL: request.RepoURL, Key: request.Key})
	if err != nil || status != ReviewOverrideNotShared {
		t.Fatalf("undo = %q, %v", status, err)
	}
	// A kept body goes to the route its kind names, as it was.
	if _, err = client.PostReviewOverride(ctx, true, []byte(`{"key":"k"}`)); err != nil {
		t.Fatal(err)
	}
	want := []seen{
		{"GET", "/v1/review-overrides", "repoUrl=https%3A%2F%2Fgithub.com%2Fo%2Fr", "ws-1", "Bearer token", ""},
		{"POST", "/v1/review-overrides", "", "ws-1", "Bearer token", `{"repoUrl":"https://github.com/o/r","key":"rv-0123456789ab","finding":{"path":"a.go","startLine":3,"endLine":4,"title":"t"},"reason":"why","lineFingerprints":[],"cliVersion":"test","actor":{"kind":"person"}}`},
		{"POST", "/v1/review-overrides/undo", "", "ws-1", "Bearer token", `{"repoUrl":"https://github.com/o/r","key":"rv-0123456789ab"}`},
		{"POST", "/v1/review-overrides/undo", "", "ws-1", "Bearer token", `{"key":"k"}`},
	}
	if len(requests) != len(want) {
		t.Fatalf("requests = %+v", requests)
	}
	for i := range want {
		if requests[i] != want[i] {
			t.Errorf("request %d = %+v, want %+v", i, requests[i], want[i])
		}
	}
	// A refusal is the service's error, with its status.
	client.Workspace = "refuse"
	var refused *Error
	if _, err = client.ShareReviewOverride(ctx, request); !errors.As(err, &refused) || refused.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("refusal = %v", err)
	}
	if encoded, _ := json.Marshal(UndoReviewOverrideRequest{Key: "k", Actor: &ReviewOverrideActor{Kind: ReviewOverrideActorAgent, Harness: "codex"}}); string(encoded) != `{"repoUrl":"","key":"k","actor":{"kind":"agent","harness":"codex"}}` {
		t.Fatalf("undo body = %s", encoded)
	}
}
