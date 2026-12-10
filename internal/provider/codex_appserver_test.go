package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/usage"
)

func TestCodexRedeemGoesThroughAppServer(t *testing.T) {
	fakeCodexHome(t)
	useTransport(t, func(req *http.Request) (*http.Response, error) {
		t.Fatalf("the HTTP endpoint was called although the app-server answered: %s", req.URL)
		return nil, nil
	})
	var gotMethod string
	var gotParams map[string]string
	fakeCodexAppServer(t, func(method string, params any) (json.RawMessage, error) {
		gotMethod = method
		gotParams, _ = params.(map[string]string)
		return json.RawMessage(`{"outcome":"nothingToReset"}`), nil
	})

	got, err := NewCodex(testCodexAccount(config.ProviderConfig{})).RedeemResetCredit(context.Background(),
		usage.ResetCredit{ID: "RateLimitResetCredit_abc"})
	if err != nil || got.Outcome != RedeemNothingToReset {
		t.Fatalf("outcome = %q (err %v), want %q", got, err, RedeemNothingToReset)
	}
	if gotMethod != "account/rateLimitResetCredit/consume" {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotParams["creditId"] != "RateLimitResetCredit_abc" || gotParams["idempotencyKey"] == "" {
		t.Fatalf("params = %v, want the credit id and an idempotency key", gotParams)
	}
}

// A JSON-RPC error that is not "method not found" may come from the backend, so
// it must not trigger a second attempt over HTTP.
func TestCodexRedeemDoesNotFallBackAfterABackendError(t *testing.T) {
	fakeCodexHome(t)
	useTransport(t, func(req *http.Request) (*http.Response, error) {
		t.Fatalf("fell back to HTTP after the app-server answered with an error")
		return nil, nil
	})
	fakeCodexAppServer(t, func(string, any) (json.RawMessage, error) {
		return nil, &codexRPCError{Code: -32000, Message: "upstream failure"}
	})
	if _, err := NewCodex(testCodexAccount(config.ProviderConfig{})).RedeemResetCredit(context.Background(), usage.ResetCredit{}); err == nil {
		t.Fatal("expected the app-server error")
	}
}

func TestCodexAutoRedeemTargetsTheExpiringCreditByID(t *testing.T) {
	fakeCodexHome(t)
	var params map[string]string
	fakeCodexAppServer(t, func(_ string, p any) (json.RawMessage, error) {
		params, _ = p.(map[string]string)
		return json.RawMessage(`{"outcome":"reset"}`), nil
	})
	now := time.Now()
	u := &usage.Usage{ResetCredits: &usage.ResetCredits{AvailableCount: 2, Credits: []usage.ResetCredit{
		{ID: "later", Status: "available", ExpiresAt: now.Add(20 * 24 * time.Hour)},
		{ID: "soon", Status: "available", ExpiresAt: now.Add(30 * time.Minute)},
	}}}
	got, err := NewCodex(testCodexAccount(config.ProviderConfig{})).AutoRedeemResetCredit(context.Background(), u)
	if err != nil || got.Outcome != RedeemReset {
		t.Fatalf("outcome = %q (err %v)", got, err)
	}
	if params["creditId"] != "soon" {
		t.Fatalf("creditId = %q, want the credit about to lapse", params["creditId"])
	}
	if params["idempotencyKey"] != creditIdempotencyKey(usage.ResetCredit{ID: "soon"}) {
		t.Fatalf("idempotencyKey is not derived from the credit, so a lost response could spend twice")
	}
}

// fakeServer answers the handshake and then the request, interleaving the
// notifications a real app-server pushes unprompted.
func fakeServer(t *testing.T, answer string) (io.Writer, io.Reader, <-chan map[string]any) {
	t.Helper()
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()
	got := make(chan map[string]any, 1)
	go func() {
		defer respW.Close()
		in := bufio.NewScanner(reqR)
		for in.Scan() {
			var msg map[string]any
			_ = json.Unmarshal(in.Bytes(), &msg)
			switch msg["method"] {
			case "initialize":
				io.WriteString(respW, `{"method":"account/updated","params":{}}`+"\n")
				io.WriteString(respW, `{"id":0,"result":{"userAgent":"x"}}`+"\n")
			case "initialized":
			default:
				got <- msg
				io.WriteString(respW, `{"method":"remoteControl/status/changed","params":{}}`+"\n")
				io.WriteString(respW, answer+"\n")
				return
			}
		}
	}()
	t.Cleanup(func() { reqR.Close(); respR.Close() })
	return reqW, respR, got
}

func TestCodexRPCExchangeSkipsNotifications(t *testing.T) {
	w, r, got := fakeServer(t, `{"id":1,"result":{"outcome":"reset"}}`)
	result, err := codexRPCExchange(w, r, "account/rateLimitResetCredit/consume", map[string]string{"idempotencyKey": "k"})
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if string(result) != `{"outcome":"reset"}` {
		t.Fatalf("result = %s", result)
	}
	req := <-got
	if req["method"] != "account/rateLimitResetCredit/consume" {
		t.Fatalf("request = %v", req)
	}
}

func TestCodexRPCExchangeMethodNotFoundIsUnavailable(t *testing.T) {
	w, r, _ := fakeServer(t, `{"id":1,"error":{"code":-32601,"message":"unknown method"}}`)
	_, err := codexRPCExchange(w, r, "account/rateLimitResetCredit/consume", nil)
	if !errors.Is(err, errCodexAppServerUnavailable) {
		t.Fatalf("err = %v, want errCodexAppServerUnavailable so the caller can fall back", err)
	}
}

func TestCodexRPCExchangeUnknownVariantIsUnavailable(t *testing.T) {
	w, r, _ := fakeServer(t, `{"id":1,"error":{"code":-32600,"message":"Invalid request: unknown variant `+"`"+`account/x`+"`"+`, expected one of …"}}`)
	_, err := codexRPCExchange(w, r, "account/x", nil)
	if !errors.Is(err, errCodexAppServerUnavailable) {
		t.Fatalf("err = %v, want errCodexAppServerUnavailable", err)
	}
}

func TestCodexRPCExchangeServerGoneBeforeAnswer(t *testing.T) {
	_, err := codexRPCExchange(io.Discard, strings.NewReader(""), "x", nil)
	if !errors.Is(err, errCodexAppServerUnavailable) {
		t.Fatalf("err = %v: a server that dies during the handshake never saw the request", err)
	}
}

func TestCodexHooksUsesTheSelectedHome(t *testing.T) {
	old := codexAppServerCall
	var gotHome string
	codexAppServerCall = func(_ context.Context, home, method string, _ any) (json.RawMessage, error) {
		gotHome = home
		if method != "hooks/list" {
			t.Fatalf("method = %q", method)
		}
		return json.RawMessage(`{"data":[]}`), nil
	}
	t.Cleanup(func() { codexAppServerCall = old })
	if _, err := CodexHooks(context.Background(), "/work/codex"); err != nil {
		t.Fatal(err)
	}
	if gotHome != "/work/codex" {
		t.Fatalf("home = %q, want the selected account's home", gotHome)
	}
}

func TestCodexUsesTheSelectedHomeNotTheAmbientOne(t *testing.T) {
	ambient := t.TempDir()
	selected := t.TempDir()
	write := func(dir, token, account string) {
		body := `{"tokens":{"access_token":"` + token + `","refresh_token":"refresh-` + token + `","account_id":"` + account + `"}}`
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(ambient, "ambient-token", "ambient-account")
	write(selected, "selected-token", "selected-account")
	t.Setenv("CODEX_HOME", ambient)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	oldServer := codexAppServerCall
	var appServerHome string
	codexAppServerCall = func(_ context.Context, home, _ string, _ any) (json.RawMessage, error) {
		appServerHome = home
		return nil, fmt.Errorf("%w: test", errCodexAppServerUnavailable)
	}
	t.Cleanup(func() { codexAppServerCall = oldServer })

	var sawUsageAuth, sawRedeemAuth string
	useTransport(t, func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/backend-api/wham/usage":
			sawUsageAuth = req.Header.Get("Authorization")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
		case "/backend-api/wham/rate-limit-reset-credits":
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"available_count":0}`)), Request: req}, nil
		case "/backend-api/wham/rate-limit-reset-credits/consume":
			sawRedeemAuth = req.Header.Get("Authorization")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"code":"nothingToReset"}`)), Request: req}, nil
		default:
			t.Fatalf("unexpected request %s", req.URL)
			return nil, nil
		}
	})

	account := config.Account{Key: config.AccountKey{Kind: "codex", Name: "work"}, CredentialDir: selected}
	p := NewCodex(account)
	if _, err := p.ReadUsage(context.Background()); err != nil {
		t.Fatalf("ReadUsage: %v", err)
	}
	if sawUsageAuth != "Bearer selected-token" {
		t.Fatalf("usage Authorization = %q", sawUsageAuth)
	}
	if _, err := p.RedeemResetCredit(context.Background(), usage.ResetCredit{}); err != nil {
		t.Fatalf("RedeemResetCredit: %v", err)
	}
	if appServerHome != selected {
		t.Fatalf("app-server home = %q, want %q", appServerHome, selected)
	}
	if sawRedeemAuth != "Bearer selected-token" {
		t.Fatalf("redeem Authorization = %q", sawRedeemAuth)
	}
	for _, dir := range []string{ambient, selected} {
		data, err := os.ReadFile(filepath.Join(dir, "auth.json"))
		if err != nil {
			t.Fatal(err)
		}
		if dir == ambient && !strings.Contains(string(data), "ambient-token") {
			t.Fatalf("ambient auth changed: %s", data)
		}
		if dir == selected && !strings.Contains(string(data), "selected-token") {
			t.Fatalf("selected auth changed: %s", data)
		}
	}
}

func TestCodexAppServerChildGetsTheSelectedHome(t *testing.T) {
	ambient := t.TempDir()
	selected := t.TempDir()
	t.Setenv("CODEX_HOME", ambient)
	marker := filepath.Join(t.TempDir(), "codex-home")
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s' \"$CODEX_HOME\" > " + marker + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := runCodexAppServer(context.Background(), selected, "test/method", nil); err == nil {
		t.Fatal("expected the fake codex to fail")
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != selected {
		t.Fatalf("CODEX_HOME = %q, want %q", got, selected)
	}
}
