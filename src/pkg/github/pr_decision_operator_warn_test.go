package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestWarnOperatorApprovalDeadlineIsNotWarning(t *testing.T) {
	var buf bytes.Buffer
	c := &Client{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	c.warnOperatorApproval("native approval stands; external reporting incomplete", "o/r", 1, "h", fmt.Errorf("label: %w", context.DeadlineExceeded))
	if strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("deadline exceeded must not log at WARN: %s", buf.String())
	}
	buf.Reset()
	c.warnOperatorApproval("native approval stands; external reporting incomplete", "o/r", 1, "h", errors.New("403 forbidden"))
	if !strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("other errors must still warn: %s", buf.String())
	}
}
