// main.go
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type loggingResponseWriter struct {
	http.ResponseWriter
	status int
}

func (lw *loggingResponseWriter) WriteHeader(code int) {
	lw.status = code
	lw.ResponseWriter.WriteHeader(code)
}

func main() {
	listenAddr := flag.String("listen", ":4141", "listen address")
	upstream := flag.String("upstream", "https://api.openai.com", "upstream base URL")
	key := flag.String("key", "", "OpenAI API key (or set OPENAI_API_KEY)")
	flag.Parse()

	apiKey := strings.TrimSpace(*key)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	if apiKey == "" {
		log.Fatal("missing OpenAI API key: pass -key or set OPENAI_API_KEY")
	}

	upstreamURL, err := url.Parse(*upstream)
	if err != nil {
		log.Fatalf("invalid upstream URL: %v", err)
	}
	if upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		log.Fatalf("upstream must include scheme and host, got: %q", *upstream)
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      100,
		IdleConnTimeout:   90 * time.Second,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
	}

	client := &http.Client{
		Transport: transport,
		// Don’t set Timeout here; we want streaming/long requests to pass through.
	}

	handler := func(w http.ResponseWriter, r *http.Request) {

		start := time.Now()

		lw := &loggingResponseWriter{
			ResponseWriter: w,
			status:         http.StatusOK,
		}

		// Build target URL: upstream base + original path + original query.
		target := *upstreamURL
		target.Path = singleJoiningSlash(upstreamURL.Path, r.URL.Path)
		target.RawQuery = r.URL.RawQuery

		log.Print("Received request")

		// Clone the incoming request with a cancellable context.
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		outReq, err := http.NewRequestWithContext(ctx, r.Method, target.String(), r.Body)
		if err != nil {
			http.Error(w, "failed to create upstream request", http.StatusInternalServerError)
			return
		}

		// Copy headers as-is (minus hop-by-hop), then enrich with Authorization.
		outReq.Header = cloneHeader(r.Header)
		removeHopByHopHeaders(outReq.Header)

		// Always set OpenAI auth header (overrides any incoming Authorization).
		outReq.Header.Set("Authorization", "Bearer "+apiKey)

		// Preserve host handling: let Transport set Host from URL by default.
		// If you need to force Host, uncomment:
		// outReq.Host = upstreamURL.Host

		resp, err := client.Do(outReq)
		if err != nil {
			http.Error(w, "upstream request failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		// Copy response headers/status/body unchanged (minus hop-by-hop).
		removeHopByHopHeaders(resp.Header)
		copyHeader(lw.Header(), resp.Header)
		lw.WriteHeader(resp.StatusCode)

		// Stream body back without modification.
		if _, err := io.Copy(w, resp.Body); err != nil {
			// Client may have gone away; just log.
			log.Printf("io.Copy error: %v", err)
		}

		duration := time.Since(start)
		clientIP := r.RemoteAddr
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			clientIP = host
		}

		log.Printf(
			"%s %s -> %d (%s) from %s",
			r.Method,
			r.URL.RequestURI(),
			lw.status,
			duration,
			clientIP,
		)
	}

	server := &http.Server{
		Addr:              *listenAddr,
		Handler:           http.HandlerFunc(handler),
		ReadHeaderTimeout: 15 * time.Second,
	}

	log.Printf("listening on %s -> %s", *listenAddr, upstreamURL.String())
	log.Fatal(server.ListenAndServe())
}

func cloneHeader(h http.Header) http.Header {
	c := make(http.Header, len(h))
	for k, vv := range h {
		vv2 := make([]string, len(vv))
		copy(vv2, vv)
		c[k] = vv2
	}
	return c
}

func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// Hop-by-hop headers must not be forwarded (RFC 7230, 6.1).
func removeHopByHopHeaders(h http.Header) {
	// Connection-specific headers can list additional hop-by-hop headers.
	if c := h.Get("Connection"); c != "" {
		for _, f := range strings.Split(c, ",") {
			if name := strings.TrimSpace(f); name != "" {
				h.Del(name)
			}
		}
	}
	h.Del("Connection")
	h.Del("Proxy-Connection")
	h.Del("Keep-Alive")
	h.Del("Proxy-Authenticate")
	h.Del("Proxy-Authorization")
	h.Del("Te")
	h.Del("Trailer")
	h.Del("Transfer-Encoding")
	h.Del("Upgrade")
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	default:
		return a + b
	}
}

