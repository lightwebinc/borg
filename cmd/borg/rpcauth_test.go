package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRPCBasicAuth: a -settle RPC client sends basic auth from the URL's
// userinfo or from BORG_RPC_USER/BORG_RPC_PASS, and its URL and errors
// carry no secret.
func TestRPCBasicAuth(t *testing.T) {
	var user, pass string
	var ok bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok = r.BasicAuth()
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	env := map[string]string{"BORG_RPC_USER": "envuser", "BORG_RPC_PASS": "envsecret"}
	cases := []struct{ raw, user, pass string }{
		{srv.URL + "/", "envuser", "envsecret"},
		{strings.Replace(srv.URL, "http://", "http://urluser:urlsecret@", 1) + "/", "urluser", "urlsecret"},
	}
	for _, c := range cases {
		r, err := rpcClient(c.raw, func(k string) string { return env[k] })
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.URL, "secret") {
			t.Fatalf("URL keeps the password: %s", r.URL)
		}
		err = r.Call(context.Background(), "getinfo", nil, nil)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("error %v: want a 401 without the password", err)
		}
		if !ok || user != c.user || pass != c.pass {
			t.Fatalf("basic auth %q %q %v, want %q %q", user, pass, ok, c.user, c.pass)
		}
	}
	if _, err := rpcClient("http://u:topsecret@", func(string) string { return "" }); err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("bad URL error %v", err)
	}
}
