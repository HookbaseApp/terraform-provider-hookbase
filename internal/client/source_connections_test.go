package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func connectionTestClient(srv *httptest.Server) *Client {
	return &Client{BaseURL: srv.URL, OrganizationID: "org-1", APIKey: "key", HTTPClient: srv.Client()}
}

// Connecting registers a webhook at the provider. A second PUT after a failure that may have come
// after the API acted could register a second one and spends the connect limit, so it is sent once.
func TestConnectSourceIsSentOnce(t *testing.T) {
	waitsOf(t)
	req := ConnectSourceRequest{Provider: "stripe", Credential: "rk_test_secretvalue"}

	for _, status := range []int{http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusInternalServerError, http.StatusTooManyRequests} {
		srv, n := countingServer(t, status, "1", 0)
		_, _, err := connectionTestClient(srv).ConnectSource(context.Background(), "src_1", req)
		if err == nil || atomic.LoadInt32(n) != 1 {
			t.Errorf("connect with a %d: err = %v after %d sends, want an error after 1", status, err, atomic.LoadInt32(n))
		}
	}

	srv, n := countingServer(t, http.StatusCreated, "", 300*time.Millisecond)
	hc := srv.Client()
	hc.Timeout = 50 * time.Millisecond
	c := &Client{BaseURL: srv.URL, OrganizationID: "org-1", APIKey: "key", HTTPClient: hc}
	if _, _, err := c.ConnectSource(context.Background(), "src_1", req); err == nil || atomic.LoadInt32(n) != 1 {
		t.Errorf("connect that timed out: err = %v after %d sends, want 1", err, atomic.LoadInt32(n))
	}
}

// A key replacement is sent once too; turning recovery on or off is retried like any PATCH.
func TestUpdateSourceConnectionRetriesOnlyWithoutAKey(t *testing.T) {
	waitsOf(t)
	key := "rk_test_replacement"
	srv, n := countingServer(t, http.StatusServiceUnavailable, "1", 0)
	if _, err := connectionTestClient(srv).UpdateSourceConnection(context.Background(), "src_1", UpdateSourceConnectionRequest{Credential: &key}); err == nil || atomic.LoadInt32(n) != 1 {
		t.Errorf("key replacement with a 503: err = %v after %d sends, want 1", err, atomic.LoadInt32(n))
	}
	on := true
	srv, n = countingServer(t, http.StatusServiceUnavailable, "1", 0)
	if _, err := connectionTestClient(srv).UpdateSourceConnection(context.Background(), "src_1", UpdateSourceConnectionRequest{ReconcileEnabled: &on}); err == nil || atomic.LoadInt32(n) != int32(maxAttempts) {
		t.Errorf("recovery toggle with a 503: err = %v after %d sends, want %d", err, atomic.LoadInt32(n), maxAttempts)
	}
}

func TestConnectSourceErrorKeepsCodeAndRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1800")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, `{"error":"Too many connection attempts","code":"RATE_LIMITED","retryAfter":1800}`)
	}))
	t.Cleanup(srv.Close)
	_, _, err := connectionTestClient(srv).ConnectSource(context.Background(), "src_1", ConnectSourceRequest{Provider: "stripe", Credential: "rk_test_x"})
	var se *StatusError
	if !HasCode(err, "RATE_LIMITED") || !errors.As(err, &se) || se.RetryAfter != 1800 {
		t.Errorf("err = %#v, want code RATE_LIMITED and retryAfter 1800", err)
	}
}

// The connection endpoints: paths, bodies, and the key in the PUT body only.
func TestSourceConnectionRequests(t *testing.T) {
	var calls []string
	var putBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		conn := `{"id":"c1","provider":"github","environment":"live","status":"active","credentialHint":"github_pat_…ab12","events":["push"],"githubTarget":{"kind":"repo","owner":"acme","repo":"api"},"reconcileEnabled":true}`
		switch r.Method {
		case http.MethodGet:
			_, _ = fmt.Fprintf(w, `{"connection":%s}`, conn)
		case http.MethodPut:
			_ = json.Unmarshal(body, &putBody)
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"connection":%s,"warnings":["another webhook"]}`, conn)
		case http.MethodPatch:
			_, _ = fmt.Fprintf(w, `{"connection":%s}`, conn)
		case http.MethodDelete:
			_, _ = fmt.Fprint(w, `{"success":true,"remoteRemoved":false,"retrying":true,"message":"GitHub was unreachable"}`)
		}
	}))
	t.Cleanup(srv.Close)
	c := connectionTestClient(srv)
	ctx := context.Background()

	repo := "acme/api"
	conn, warnings, err := c.ConnectSource(ctx, "my source", ConnectSourceRequest{Provider: "github", Credential: "github_pat_secret", Events: []string{"push"}, GithubRepository: &repo})
	if err != nil || conn.GithubTarget.Repo != "api" || len(warnings) != 1 {
		t.Fatalf("connect: %v %+v %v", err, conn, warnings)
	}
	if putBody["credential"] != "github_pat_secret" || putBody["githubRepository"] != "acme/api" {
		t.Errorf("PUT body = %v", putBody)
	}
	if _, ok := putBody["githubOrganization"]; ok {
		t.Errorf("PUT body has githubOrganization: %v", putBody)
	}
	if _, err := c.GetSourceConnection(ctx, "my source"); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := c.UpdateSourceConnection(ctx, "my source", UpdateSourceConnectionRequest{ReconcileEnabled: &off}); err != nil {
		t.Fatal(err)
	}
	res, err := c.DisconnectSource(ctx, "my source")
	if err != nil || !res.Retrying || res.Message == nil {
		t.Fatalf("disconnect: %v %+v", err, res)
	}
	want := []string{
		"PUT /api/organizations/org-1/sources/my%20source/connection",
		"GET /api/organizations/org-1/sources/my%20source/connection",
		"PATCH /api/organizations/org-1/sources/my%20source/connection",
		"DELETE /api/organizations/org-1/sources/my%20source/connection",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestSourceConnectionRequestsDoNotPrintTheKey(t *testing.T) {
	key := "rk_live_supersecretvalue"
	for _, s := range []string{
		fmt.Sprint(ConnectSourceRequest{Provider: "stripe", Credential: key}),
		fmt.Sprintf("%v %+v %#v", ConnectSourceRequest{Credential: key}, ConnectSourceRequest{Credential: key}, ConnectSourceRequest{Credential: key}),
		fmt.Sprintf("%v %+v %#v", UpdateSourceConnectionRequest{Credential: &key}, UpdateSourceConnectionRequest{Credential: &key}, UpdateSourceConnectionRequest{Credential: &key}),
	} {
		if strings.Contains(s, key) {
			t.Errorf("formatted request shows the key: %s", s)
		}
	}
}
