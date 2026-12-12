package webhook

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"time"
)

const deliveryTimeout = 10 * time.Second

type Deliverer struct {
	Client *http.Client
}

func (d *Deliverer) Deliver(ctx context.Context, url string, body []byte) error {
	ctx, _ = context.WithTimeout(ctx, deliveryTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.Client.Do(req)
	if err != nil {
		return fmt.Errorf("deliver to %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("deliver to %s: status %d", url, resp.StatusCode)
	}
	return nil
}
