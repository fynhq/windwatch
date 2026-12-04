package model

import "testing"

func TestWebhookNotificationTargetHidesPathAndQuery(t *testing.T) {
	channel := NotificationChannel{
		Type:       NotificationChannelWebhook,
		WebhookURL: "https://hooks.example.com/services/SECRET?token=SECRET",
	}
	if got := channel.NotificationTarget(); got != "https://hooks.example.com" {
		t.Fatalf("NotificationTarget = %q, want origin only", got)
	}
}

func TestWebhookRetryTargetChangesWithPathAndFormat(t *testing.T) {
	base := NotificationChannel{
		Type:          NotificationChannelWebhook,
		WebhookURL:    "https://hooks.example.com/services/A?token=one",
		WebhookFormat: WebhookFormatGeneric,
	}
	first := base.WebhookRetryTarget()
	if first == "" || first == base.NotificationTarget() {
		t.Fatalf("retry target = %q, want origin plus fingerprint", first)
	}
	changedPath := base
	changedPath.WebhookURL = "https://hooks.example.com/services/B?token=one"
	if changedPath.WebhookRetryTarget() == first {
		t.Fatal("retry target did not change with URL path")
	}
	changedFormat := base
	changedFormat.WebhookFormat = WebhookFormatDingTalk
	if changedFormat.WebhookRetryTarget() == first {
		t.Fatal("retry target did not change with webhook format")
	}
}

func TestWebhookURLRejectsUserInfo(t *testing.T) {
	channel := NotificationChannel{
		Name:          "Hook",
		Type:          NotificationChannelWebhook,
		WebhookURL:    "https://user:pass@example.com/hook",
		WebhookFormat: WebhookFormatGeneric,
	}
	if err := channel.Validate(); err != ErrChannelWebhookURL {
		t.Fatalf("Validate error = %v, want ErrChannelWebhookURL", err)
	}
}
