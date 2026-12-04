package helper

import (
	"context"
	"encoding/json"
	"io"
	"net"
)

// Client calls the helper over its unix socket. Use ctx for timeouts.
type Client struct {
	Socket string
}

// Call runs action with args and decodes the result into out (if non-nil).
// Helper-side failures are returned as *Error.
func (c *Client) Call(ctx context.Context, action string, args, out any) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(conn).Encode(Request{Action: action, Args: raw}); err != nil {
		return err
	}
	var resp Response
	if err := json.NewDecoder(io.LimitReader(conn, MaxRequestBytes)).Decode(&resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}
