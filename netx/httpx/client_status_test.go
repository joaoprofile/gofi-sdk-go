package httpx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func executeAgainst(t *testing.T, server *httptest.Server, retries uint8, disableRetryOn429 bool) error {
	t.Helper()
	client := newTestClient(server, retries, time.Millisecond)
	client.DisableRetryOn429 = disableRetryOn429
	_, err := NewRequest[any](context.Background(), client, http.MethodGet, "/").Execute()
	require.Error(t, err)
	return err
}

func fixedStatusServer(status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	}))
}

func TestStatusOf_ClientErrorReportsTheReceivedStatus(t *testing.T) {
	server := fixedStatusServer(http.StatusBadRequest)
	defer server.Close()

	assert.Equal(t, http.StatusBadRequest, StatusOf(executeAgainst(t, server, 0, false)))
}

func TestStatusOf_ServerErrorReportsTheReceivedStatus(t *testing.T) {
	server := fixedStatusServer(http.StatusBadGateway)
	defer server.Close()

	assert.Equal(t, http.StatusBadGateway, StatusOf(executeAgainst(t, server, 0, false)))
}

func TestStatusOf_NetworkErrorHasNoStatus(t *testing.T) {
	server := fixedStatusServer(http.StatusOK)
	server.Close()

	err := executeAgainst(t, server, 0, false)

	assert.Equal(t, http.StatusServiceUnavailable, FromError(err).Status)
	assert.Equal(t, 0, StatusOf(err))
}

func TestStatusOf_RateLimitSurfacedReportsTooManyRequests(t *testing.T) {
	server := fixedStatusServer(http.StatusTooManyRequests)
	defer server.Close()

	assert.Equal(t, http.StatusTooManyRequests, StatusOf(executeAgainst(t, server, 0, true)))
}

func TestStatusOf_RateLimitExhaustedReportsTooManyRequestsNotTimeout(t *testing.T) {
	server := fixedStatusServer(http.StatusTooManyRequests)
	defer server.Close()

	err := executeAgainst(t, server, 1, false)

	assert.Equal(t, http.StatusRequestTimeout, FromError(err).Status)
	assert.Equal(t, http.StatusTooManyRequests, StatusOf(err))
}

func TestStatusOf_WrappedHttpError(t *testing.T) {
	server := fixedStatusServer(http.StatusConflict)
	defer server.Close()

	err := fmt.Errorf("send price: %w", executeAgainst(t, server, 0, false))

	assert.Equal(t, http.StatusConflict, StatusOf(err))
}

func TestStatusOf_ErrorWithoutHttpExchange(t *testing.T) {
	assert.Equal(t, 0, StatusOf(nil))
	assert.Equal(t, 0, StatusOf(errors.New("withheld by the local quota")))
	assert.Equal(t, 0, StatusOf(FromError(errors.New("withheld by the local quota"))))
}

func TestStatusOf_ErrorBuiltByTheCallerKeepsItsStatus(t *testing.T) {
	assert.Equal(t, http.StatusBadRequest, StatusOf(NewAPIError(http.StatusBadRequest, "bad", nil)))

	parsed, err := ParseError(`{"message":"bad","status":422}`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnprocessableEntity, StatusOf(parsed))
}

// Callers told a timeout from a refused connection only by matching the error
// text: the transport error was flattened into a string.
func TestHttpError_UnwrapsTheTransportError(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer slow.Close()
	client := newTestClient(slow, 0, time.Millisecond)
	client.Client.Timeout = 20 * time.Millisecond
	_, err := NewRequest[any](context.Background(), client, http.MethodGet, "/").Execute()
	require.Error(t, err)

	var netErr net.Error
	require.True(t, errors.As(err, &netErr), "the transport error is reachable")
	assert.True(t, netErr.Timeout())
	assert.Equal(t, 0, StatusOf(err))

	refused := fixedStatusServer(http.StatusOK)
	refused.Close()
	err = executeAgainst(t, refused, 0, false)
	var opErr *net.OpError
	assert.True(t, errors.As(err, &opErr), "a refused connection is a *net.OpError")
}
