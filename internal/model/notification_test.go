package model

import (
	"errors"
	"testing"
	"time"
)

func TestParseNotificationPolicyRejectsExplicitZeroInterval(t *testing.T) {
	if _, err := ParseNotificationPolicy("0", "0", "0", "30"); !errors.Is(err, ErrReminderInterval) {
		t.Fatalf("zero warning interval error = %v, want ErrReminderInterval", err)
	}
	if _, err := ParseNotificationPolicy("0", "60", "0", "0"); !errors.Is(err, ErrReminderInterval) {
		t.Fatalf("zero failure interval error = %v, want ErrReminderInterval", err)
	}
	policy, err := ParseNotificationPolicy("0", "", "0", "")
	if err != nil {
		t.Fatalf("blank intervals should use defaults: %v", err)
	}
	if policy.WarningReminderInterval != 24*time.Hour || policy.FailureReminderInterval != 30*time.Minute {
		t.Fatalf("default intervals = %s/%s", policy.WarningReminderInterval, policy.FailureReminderInterval)
	}
	if _, err := ParseNotificationPolicy("0", "1", "0", "1"); err != nil {
		t.Fatalf("minimum intervals rejected: %v", err)
	}
}
