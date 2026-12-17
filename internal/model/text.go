package model

import "strings"

const MaxErrorMessageBytes = 512

func TruncateText(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return strings.ToValidUTF8(value[:limit], "")
}

func TruncateErrorText(value string) string {
	return TruncateText(value, MaxErrorMessageBytes)
}
