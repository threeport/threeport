package v0

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serveModuleProxy sends a GET for a module route through the proxy handler
// for an endpoint and returns what the core API would answer.
func serveModuleProxy(t *testing.T, endpoint string) *httptest.ResponseRecorder {
	t.Helper()

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/v0/module-objects/1", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	handler := moduleProxyHandler("http", http.DefaultTransport, endpoint)
	require.NoError(t, handler(c))

	return rec
}

// closedEndpoint returns a loopback address that accepts no connections.
func closedEndpoint(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	endpoint := listener.Addr().String()
	require.NoError(t, listener.Close())

	return endpoint
}

// endpointOf returns the host and port of a test server.
func endpointOf(t *testing.T, server *httptest.Server) string {
	t.Helper()

	serverUrl, err := url.Parse(server.URL)
	require.NoError(t, err)

	return serverUrl.Host
}

// TestModuleProxyNotInstalled covers a module route whose module API has
// nothing listening: the core API answers with a threeport response saying the
// module API is not installed, not an empty body.
func TestModuleProxyNotInstalled(t *testing.T) {
	rec := serveModuleProxy(t, closedEndpoint(t))

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), echo.MIMEApplicationJSON)

	var response struct {
		Status struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Error   string `json:"error"`
		}
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response), "body: %q", rec.Body.String())
	assert.Equal(t, http.StatusBadGateway, response.Status.Code)
	assert.Equal(t, http.StatusText(http.StatusBadGateway), response.Status.Message)
	assert.Equal(t, "module API is not installed", response.Status.Error)
}

// TestModuleProxyAnsweringModuleApi covers a module API that answers: its
// status and body, error or not, reach the client unchanged.
func TestModuleProxyAnsweringModuleApi(t *testing.T) {
	const body = `{"Status":{"code":404,"message":"Not Found","error":"record not found"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	rec := serveModuleProxy(t, endpointOf(t, server))

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, body, rec.Body.String())
}

// TestModuleProxyOtherError covers a module API that accepts the connection
// and then drops it without answering. That is not evidence the module API is
// missing, so the response is the default empty 502 rather than "not
// installed".
func TestModuleProxyOtherError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		require.True(t, ok)
		conn, _, err := hijacker.Hijack()
		require.NoError(t, err)
		_ = conn.Close()
	}))
	defer server.Close()

	rec := serveModuleProxy(t, endpointOf(t, server))

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Empty(t, rec.Body.String())
}
