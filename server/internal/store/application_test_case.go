package store

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// PrefixApplicationTestCase identifies persisted application test cases.
const PrefixApplicationTestCase IDPrefix = "atc_"

// ApplicationTestCase is one saved Starlark test script for an application.
// It executes in the prepared application's environment with notebook globals,
// `test.monkey_patch`, and `assert.*` in scope.
type ApplicationTestCase struct {
	ID            string    `json:"id"`
	ApplicationID string    `json:"application_id"`
	WorkspaceID   string    `json:"workspace_id"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	Code          string    `json:"code"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ApplicationTestCaseResult captures the outcome of running one test case.
type ApplicationTestCaseResult struct {
	CaseID       string `json:"case_id"`
	CaseName     string `json:"case_name"`
	Status       string `json:"status"` // "passed" | "failed"
	DurationMs   int64  `json:"duration_ms"`
	Steps        int64  `json:"steps"`
	Stdout       string `json:"stdout,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// ApplicationTestSuiteRun records the bounded result of running an
// application's full test suite against one exact candidate digest.
type ApplicationTestSuiteRun struct {
	ApplicationID string                      `json:"application_id"`
	WorkspaceID   string                      `json:"workspace_id"`
	Candidate     string                      `json:"candidate"`
	Status        string                      `json:"status"` // "passed" | "failed"
	Total         int                         `json:"total"`
	Passed        int                         `json:"passed"`
	Failed        int                         `json:"failed"`
	DurationMs    int64                       `json:"duration_ms"`
	Results       []ApplicationTestCaseResult `json:"results"`
	RunBy         string                      `json:"run_by"`
	RunAt         time.Time                   `json:"run_at"`
}

const (
	MaxApplicationTestCases = 64
	MaxTestCaseCodeBytes    = 64 << 10
)

// ValidateApplicationTestCase normalizes defaults and validates bounds.
func ValidateApplicationTestCase(tc *ApplicationTestCase) error {
	if tc == nil {
		return fmt.Errorf("%w: nil test case", ErrInvalidServingRecord)
	}
	if tc.ApplicationID == "" || tc.WorkspaceID == "" {
		return fmt.Errorf("%w: application and workspace required", ErrInvalidServingRecord)
	}
	if !utf8.ValidString(tc.Name) || strings.TrimSpace(tc.Name) == "" || utf8.RuneCountInString(tc.Name) > 128 {
		return fmt.Errorf("%w: name required, max 128 runes", ErrInvalidServingRecord)
	}
	if !utf8.ValidString(tc.Description) || utf8.RuneCountInString(tc.Description) > 500 {
		return fmt.Errorf("%w: description max 500 runes", ErrInvalidServingRecord)
	}
	if !utf8.ValidString(tc.Code) || strings.TrimSpace(tc.Code) == "" || len(tc.Code) > MaxTestCaseCodeBytes {
		return fmt.Errorf("%w: code required, valid UTF-8, max 64 KiB", ErrInvalidServingRecord)
	}
	return nil
}

// ApplicationTestCaseStore persists per-application test cases and
// candidate-scoped suite runs.
type ApplicationTestCaseStore interface {
	CreateApplicationTestCase(ctx context.Context, tc *ApplicationTestCase) error
	GetApplicationTestCase(ctx context.Context, workspaceID, appID, caseID string) (*ApplicationTestCase, error)
	ListApplicationTestCases(ctx context.Context, workspaceID, appID string) ([]*ApplicationTestCase, error)
	UpdateApplicationTestCase(ctx context.Context, tc *ApplicationTestCase) (bool, error)
	DeleteApplicationTestCase(ctx context.Context, workspaceID, appID, caseID string) (bool, error)

	SaveApplicationTestSuiteRun(ctx context.Context, run *ApplicationTestSuiteRun) error
	GetApplicationTestSuiteRun(ctx context.Context, workspaceID, appID, candidate string) (*ApplicationTestSuiteRun, error)
}
