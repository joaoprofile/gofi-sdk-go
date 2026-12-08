package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
)

type HttpError struct {
	Message string   `json:"message"`
	Err     string   `json:"error"`
	Status  int      `json:"status"`
	Cause   []string `json:"cause"`

	// exchanged marks an error raised by the client around an HTTP exchange;
	// received is then the status of the response it got, 0 when none arrived.
	exchanged bool
	received  int
	// cause is the transport error behind a request that got no response.
	cause error
}

// Unwrap exposes the transport error (timeout, refused connection, cancelled
// context) so callers can tell them apart with errors.As / errors.Is.
func (e *HttpError) Unwrap() error { return e.cause }

func NewAPIError(status int, message string, err error) *HttpError {
	if message == "" {
		message = "Internal Server Error"
	}
	if status == 0 {
		status = 500
	}
	if err == nil {
		err = errors.New("Error not cataloged")
	}

	return &HttpError{
		Message: message,
		Status:  status,
		Err:     err.Error(),
	}
}

func (e *HttpError) Error() string {
	return fmt.Sprintf("%s (status: %d, error: %s)", e.Message, e.Status, e.Err)
}

// StatusOf returns the status code of the HTTP response behind err, or 0 when
// no response was received: network error, timeout, cancelled context,
// client-side rate limiting, or an error that did not come from an HTTP
// exchange. Unlike HttpError.Status, it never reports a status the client
// made up (503 for a network error, 408 for retries exhausted on 429, 500
// for an uncataloged error). An HttpError built by the caller keeps its Status.
func StatusOf(err error) int {
	var he *HttpError
	if !errors.As(err, &he) {
		return 0
	}
	if he.exchanged {
		return he.received
	}
	return he.Status
}

func ParseError(jsonStr string) (*HttpError, error) {
	var apiError HttpError

	err := json.Unmarshal([]byte(jsonStr), &apiError)
	if err == nil {
		return &apiError, nil
	}

	var unescapedStr string
	if err := json.Unmarshal([]byte(jsonStr), &unescapedStr); err == nil {
		if err := json.Unmarshal([]byte(unescapedStr), &apiError); err == nil {
			return &apiError, nil
		}
	}

	return nil, fmt.Errorf("failed to parse error JSON: %w", err)
}

func FromError(err error) *HttpError {
	if err == nil {
		return nil
	}

	if httpErr, ok := err.(*HttpError); ok {
		return httpErr
	}

	parsedErr, parseErr := ParseError(err.Error())
	if parseErr == nil {
		return parsedErr
	}

	return &HttpError{
		Message: err.Error(),
		Status:  500,
		Err:     "Internal Server Error",
		Cause:   []string{"error not cataloged"},

		exchanged: true,
	}
}
