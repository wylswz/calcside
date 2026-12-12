package api

import (
	"errors"
	"net/http"

	"calcside/cmd/calcside/internal/api/dto"
	"calcside/cmd/calcside/internal/service"
	"calcside/internal/types"
)

func errEnv(code types.APIErrorCode, msg string) any {
	return dto.ErrorEnvelope{Error: dto.APIError{Code: code, Message: msg}}
}

// statusByCode maps wire error codes to HTTP status; codes absent from
// the table are 400.
var statusByCode = map[types.APIErrorCode]int{
	types.ErrCodeUnauthorized:     http.StatusUnauthorized,
	types.ErrCodeForbidden:        http.StatusForbidden,
	types.ErrCodeTenantSuspended:  http.StatusForbidden,
	types.ErrCodeCSRF:             http.StatusForbidden,
	types.ErrCodeNotFound:         http.StatusNotFound,
	types.ErrCodeConflict:         http.StatusConflict,
	types.ErrCodeAlreadyResolved:  http.StatusConflict,
	types.ErrCodeNotRunning:       http.StatusConflict,
	types.ErrCodeInstanceExpired:  http.StatusGone,
	types.ErrCodeInstanceRestored: http.StatusConflict,
	types.ErrCodeTooLarge:         http.StatusRequestEntityTooLarge,
	types.ErrCodeTooMany:          http.StatusTooManyRequests,
	types.ErrCodeInternal:         http.StatusInternalServerError,
	types.ErrCodeSecretsDisabled:  http.StatusServiceUnavailable,
}

func httpStatus(code types.APIErrorCode) int {
	if s, ok := statusByCode[code]; ok {
		return s
	}
	return http.StatusBadRequest
}

// fail renders an error as a rawJSON response: *service.Error keeps its
// code/message for 4xx/503; any 500 internal error is sanitized behind the
// request correlation ID in rawJSON.write while logging the underlying error.
func fail(err error) rawJSON {
	var se *service.Error
	if errors.As(err, &se) {
		status := httpStatus(se.Code)
		if status == http.StatusInternalServerError {
			return rawJSON{status, internalErrBody{err: err}}
		}
		return rawJSON{status, errEnv(se.Code, se.Msg)}
	}
	return rawJSON{http.StatusInternalServerError, internalErrBody{err: err}}
}
