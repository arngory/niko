package libcore

import (
	"context"
	"net/http"

	"libcore/latency"
)

// urlTest is a profile's latency as the app shows it (latency.URL).
func urlTest(client *http.Client, link string, timeout int32) (int32, error) {
	return latency.URL(context.Background(), client, link, timeout)
}
