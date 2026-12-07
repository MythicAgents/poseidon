//go:build (linux || darwin) && http

package profiles

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/responses"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

func TestHTTPProviderProxyConnectUsesConfiguredUserAgent(t *testing.T) {
	profile := &C2HTTP{
		provider:   &httpProvider{},
		ShouldStop: true,
		ProxyURL:   "http://proxy.invalid:8080",
		HeaderList: map[string]string{"User-Agent": "OperatorConfiguredAgent/42"},
	}
	// Initialize the production transport without sending a request.
	if _, err := profile.providerRoundTrip(nil); err == nil {
		t.Fatal("stopped profile attempted a request")
	}
	t.Cleanup(profile.provider.client.CloseIdleConnections)
	requests := make(chan *http.Request, 1)
	profile.provider.client.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		client, proxy := net.Pipe()
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		_ = proxy.SetDeadline(time.Now().Add(5 * time.Second))
		go func() {
			defer proxy.Close()
			request, _ := http.ReadRequest(bufio.NewReader(proxy))
			requests <- request
			// Stop before TLS: only the observable CONNECT headers matter here.
			_, _ = io.WriteString(proxy, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
		}()
		return client, nil
	}
	for _, userAgent := range []string{"OperatorConfiguredAgent/42", "UpdatedAgent/43"} {
		profile.UpdateConfig("Headers", `{"User-Agent":"`+userAgent+`"}`)
		if _, err := profile.provider.client.Get("https://callback.invalid/"); err == nil {
			t.Fatal("proxy rejection was ignored")
		}
		request := <-requests
		if request == nil || request.Method != http.MethodConnect {
			t.Fatal("proxy did not receive CONNECT")
		}
		if got := request.Header.Get("User-Agent"); got != userAgent {
			t.Fatalf("CONNECT User-Agent = %q, want %q", got, userAgent)
		}
	}
}

// A round trip makes one request and reports a refusal, so the session sees
// each failed attempt. The wait for reply headers is bounded; the body is not.
func TestHTTPProviderRoundTripMakesOneAttempt(t *testing.T) {
	var requests, status atomic.Int32
	status.Store(http.StatusNotFound)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, "reply")
	}))
	defer server.Close()
	profile := &C2HTTP{provider: &httpProvider{session: limitedSession{max: 1 << 20}}, BaseURL: server.URL, PostURI: "/data", Killdate: time.Now().Add(time.Hour), ProxyBypass: true, HeaderList: map[string]string{}}
	if _, err := profile.providerRoundTrip([]byte("frame")); err == nil || requests.Load() != 1 {
		t.Fatalf("refused request: err=%v requests=%d", err, requests.Load())
	}
	if transport := profile.provider.client.Transport.(*http.Transport); profile.provider.client.Timeout != 0 || transport.ResponseHeaderTimeout != providerResponseTimeout {
		t.Fatalf("timeouts: client %v, response headers %v", profile.provider.client.Timeout, transport.ResponseHeaderTimeout)
	}
	status.Store(http.StatusOK)
	if reply, err := profile.providerRoundTrip([]byte("frame")); err != nil || string(reply) != "reply" || requests.Load() != 2 {
		t.Fatalf("accepted request: %q err=%v requests=%d", reply, err, requests.Load())
	}
}

// fillReader avoids allocating an unbounded source while exercising the actual
// HTTP reader's allocation and one-byte-over limit detection.
type fillReader struct{}

func (fillReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// The response bound follows the provider's plaintext limit, and a provider
// without one is bounded by the largest message Mythic's provider API allows.
func TestHTTPProviderResponseLimitFollowsPlaintextLimit(t *testing.T) {
	beaconcryptSized := (32 << 20) - 106
	if got, want := maxProviderHTTPResponseBytes(beaconcryptSized), base64.StdEncoding.EncodedLen(beaconcryptSized+providerFrameAllowance+36); got != want {
		t.Fatalf("limit %d, want %d", got, want)
	}
	if got, want := maxProviderHTTPResponseBytes(0), base64.StdEncoding.EncodedLen(maxProviderFrameBytes+36); got != want {
		t.Fatalf("unlimited provider bound %d, want %d", got, want)
	}
	if maxProviderHTTPResponseBytes(1<<20) >= maxProviderHTTPResponseBytes(beaconcryptSized) {
		t.Fatal("a smaller plaintext limit did not shrink the response bound")
	}
	if maxProviderHTTPResponseBytes(maxProviderFrameBytes) != maxProviderHTTPResponseBytes(0) {
		t.Fatal("response bound exceeds the provider API's message limit")
	}
}

func TestHTTPProviderResponseSizeLimit(t *testing.T) {
	limit := maxProviderHTTPResponseBytes(1 << 20)
	for _, test := range []struct {
		name      string
		size      int
		wantError bool
	}{
		{name: "largest provider envelope", size: limit},
		{name: "one byte over envelope", size: limit + 1, wantError: true},
		{name: "unbounded response", size: limit + 4096, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := &io.LimitedReader{R: fillReader{}, N: int64(test.size)}
			body, err := readProviderHTTPResponse(source, limit)
			if (err != nil) != test.wantError {
				t.Fatalf("size %d: err=%v", test.size, err)
			}
			if !test.wantError && len(body) != test.size {
				t.Fatalf("response truncated to %d of %d bytes", len(body), test.size)
			}
			if read := int64(test.size) - source.N; read > int64(limit)+1 {
				t.Fatalf("read %d bytes beyond bounded response", read)
			}
		})
	}
}

func TestHTTPProviderPollSplitsAndDrainsBacklogBeforeCollecting(t *testing.T) {
	t.Cleanup(func() { responses.TaskResponses = nil })
	responses.TaskResponses = []structs.Response{
		{TaskID: "first", UserOutput: strings.Repeat("a", 30<<10)},
		{TaskID: "second", UserOutput: strings.Repeat("b", 30<<10)},
		{TaskID: "third", UserOutput: strings.Repeat("c", 30<<10)},
	}
	profile := &C2HTTP{provider: &httpProvider{session: limitedSession{max: 64 << 10}}}
	var order []string
	for i := 0; i < 3; i++ {
		message := profile.nextPollMessage()
		encoded, err := json.Marshal(message)
		if err != nil || len(encoded) > 64<<10 || message.Responses == nil {
			t.Fatalf("poll %d: %d bytes, error %v", i, len(encoded), err)
		}
		for _, response := range *message.Responses {
			order = append(order, response.TaskID)
		}
		if i == 0 {
			// Responses queued after the split wait until the backlog drains.
			responses.TaskResponses = append(responses.TaskResponses, structs.Response{TaskID: "later"})
		}
		if profile.pollBacklogged() != (i < 2) {
			t.Fatalf("poll %d: backlog=%v", i, profile.pollBacklogged())
		}
	}
	if strings.Join(order, ",") != "first,second,third" {
		t.Fatalf("split poll order: %v", order)
	}
	if message := profile.nextPollMessage(); message.Responses == nil || (*message.Responses)[0].TaskID != "later" {
		t.Fatal("new responses were not collected after the backlog drained")
	}
}
