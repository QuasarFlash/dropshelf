package mcpkind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/connector"

	"github.com/dropshelf/dropshelf/internal/store"
)

// refreshBefore is how long before an access token's expiry it is refreshed.
const refreshBefore = time.Minute

// TokenSet is what a member's connection holds, sealed: the tokens and, for a server signed in to
// with OAuth, the client dropshelf signed in as and where it refreshes.
type TokenSet struct {
	AccessToken   string    `json:"accessToken"`
	RefreshToken  string    `json:"refreshToken,omitempty"`
	Expiry        time.Time `json:"expiry,omitempty"`
	ClientID      string    `json:"clientId,omitempty"`
	ClientSecret  string    `json:"clientSecret,omitempty"`
	TokenEndpoint string    `json:"tokenEndpoint,omitempty"`
	// Static is a token the member pasted: it is never refreshed.
	Static bool `json:"static,omitempty"`
}

func (c *Client) open(conn *store.Connection) (TokenSet, error) {
	raw, err := c.Sealer.Open(conn.SecretSealed)
	if err != nil {
		return TokenSet{}, err
	}
	var ts TokenSet
	if err := json.Unmarshal(raw, &ts); err != nil {
		return TokenSet{}, errors.New("mcp: the stored connection cannot be read")
	}
	return ts, nil
}

func (c *Client) seal(ts TokenSet) ([]byte, error) {
	raw, err := json.Marshal(ts)
	if err != nil {
		return nil, err
	}
	return c.Sealer.Seal(raw)
}

// put stores a fresh, working connection for the member, replacing any they had.
func (c *Client) put(ctx context.Context, st store.Store, sourceID, userID string, ts TokenSet) error {
	sealed, err := c.seal(ts)
	if err != nil {
		return err
	}
	now := c.now()
	conn := &store.Connection{SourceID: sourceID, UserID: userID, SecretSealed: sealed, State: store.ConnConnected,
		ConnectedAt: now, LastUsedAt: now}
	if !ts.Expiry.IsZero() {
		exp := ts.Expiry
		conn.ExpiresAt = &exp
	}
	return st.Connectors().PutConnection(ctx, conn)
}

// putFor stores a member's connection made against the server cfg names, unless the source has been
// pointed elsewhere meanwhile: the row is held while it is compared and written, so a change to the
// source and this write cannot pass each other.
func (c *Client) putFor(ctx context.Context, src *store.ConnectorSource, cfg Config, userID string, ts TokenSet) error {
	return c.Store.Tx(ctx, func(tx store.Store) error {
		cur, err := tx.Connectors().LockSource(ctx, src.ID)
		if err != nil {
			return err
		}
		now, err := StoredConfig(cur.Config)
		if err != nil || serverKey(now) != serverKey(cfg) {
			return errors.New("mcp: the source changed while you were connecting; start it again")
		}
		return c.put(ctx, tx, src.ID, userID, ts)
	})
}

func (c *Client) stale(ts TokenSet) bool {
	return !ts.Static && !ts.Expiry.IsZero() && ts.RefreshToken != "" && !c.now().Before(ts.Expiry.Add(-refreshBefore))
}

// token is the member's access token for the source, refreshed first when it is about to expire,
// and when the connection it came from was made: what a later failure is held against.
func (c *Client) token(ctx context.Context, src *store.ConnectorSource, cfg Config, userID string) (string, time.Time, error) {
	if cfg.NoSignIn() {
		// The server asks for no credential, and none is sent: not even a member's who has one.
		return "", time.Time{}, nil
	}
	conn, err := c.Store.Connectors().GetConnection(ctx, src.ID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return "", time.Time{}, ErrNotConnected
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if conn.State != store.ConnConnected {
		return "", time.Time{}, ErrNeedsReauth
	}
	ts, err := c.open(conn)
	if err != nil {
		return "", time.Time{}, err
	}
	if !c.stale(ts) {
		return ts.AccessToken, conn.ConnectedAt, nil
	}
	// One refresh for every caller on this replica who found the token stale together. It runs on
	// a context of its own: the caller who happened to start it may close the tab or run out of
	// time, and by then the server may have rotated the token, so its answer must still be stored.
	ch := c.refreshes.DoChan(src.ID+"|"+userID, func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*signInTimeout)
		defer cancel()
		access, err := c.refresh(rctx, src, cfg, userID)
		return access, err
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", time.Time{}, res.Err
		}
		return res.Val.(string), conn.ConnectedAt, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", time.Time{}, connector.ErrTimeout
		}
		return "", time.Time{}, ctx.Err()
	}
}

// refresh trades the member's refresh token for a new pair. Refresh tokens rotate, so one refresh
// runs at a time for a connection, on every replica: the row is locked, read again, and refreshed
// only if it is still stale. Whoever waited reads what the first one stored.
func (c *Client) refresh(ctx context.Context, src *store.ConnectorSource, cfg Config, userID string) (string, error) {
	var access string
	var lost string
	err := c.Store.Tx(ctx, func(tx store.Store) error {
		conn, err := tx.Connectors().LockConnection(ctx, src.ID, userID)
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotConnected
		}
		if err != nil {
			return err
		}
		if conn.State != store.ConnConnected {
			return ErrNeedsReauth
		}
		ts, err := c.open(conn)
		if err != nil {
			return err
		}
		if !c.stale(ts) {
			access = ts.AccessToken
			return nil
		}
		secret, err := c.clientSecret(src, cfg, ts.ClientSecret)
		if err != nil {
			return err
		}
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {ts.RefreshToken}, "client_id": {ts.ClientID}, "resource": {cfg.URL}}
		if secret != "" {
			form.Set("client_secret", secret)
		}
		next, refused, err := c.tokenRequest(ctx, ts.TokenEndpoint, form)
		if err != nil {
			return err
		}
		// A refusal that names no error is read as the grant's: servers answer a revoked grant so.
		bare := strings.HasPrefix(refused, "400 ") || strings.HasPrefix(refused, "401 ")
		if refused != "" && refused != "invalid_grant" && !bare {
			// The server refused the request or the client, not this member's grant: a wrong
			// client secret on the source, or a server out of sorts. Signing the member out
			// would not mend it, and mending the source must be enough.
			return fmt.Errorf("mcp: the sign-in server refused to renew the sign-in: %s", refused)
		}
		if refused != "" {
			// Committed with the transaction: the state must outlive this function.
			lost = "the server refused to renew the sign-in: " + refused
			return tx.Connectors().SetConnectionState(ctx, src.ID, userID, store.ConnNeedsReauth, lost)
		}
		ts.AccessToken, ts.Expiry = next.AccessToken, next.Expiry
		if next.RefreshToken != "" {
			ts.RefreshToken = next.RefreshToken
		}
		sealed, err := c.seal(ts)
		if err != nil {
			return err
		}
		conn.SecretSealed = sealed
		conn.ExpiresAt = nil
		if !ts.Expiry.IsZero() {
			exp := ts.Expiry
			conn.ExpiresAt = &exp
		}
		access = ts.AccessToken
		return tx.Connectors().PutConnection(ctx, conn)
	})
	if err != nil {
		return "", err
	}
	if lost != "" {
		if c.OnLost != nil {
			c.OnLost(src.ID, userID)
		}
		return "", ErrNeedsReauth
	}
	return access, nil
}

// clientSecret is the secret dropshelf signs in with. A client the admin set on the source has its
// secret there, read when it is needed, so replacing it reaches every member at once. A client
// dropshelf registered itself has the secret that registration gave, kept with the connection.
func (c *Client) clientSecret(src *store.ConnectorSource, cfg Config, registered string) (string, error) {
	if cfg.OAuthClientID == "" {
		return registered, nil
	}
	if len(src.SecretSealed) == 0 && src.SecretRef == "" {
		return "", nil
	}
	secret, err := connector.ResolveSecret(src, c.Sealer, os.Getenv)
	if err != nil {
		return "", err
	}
	return string(secret), nil
}

// lose marks the connection a failed request used as needing a sign-in, and says so once. used is
// when that connection was made: a member who has signed in again since has a new one, which the
// old one's failure says nothing about.
func (c *Client) lose(ctx context.Context, sourceID, userID string, used time.Time, why string) {
	marked := false
	err := c.Store.Tx(ctx, func(tx store.Store) error {
		conn, err := tx.Connectors().LockConnection(ctx, sourceID, userID)
		if err != nil {
			return err
		}
		if conn.State != store.ConnConnected || !conn.ConnectedAt.Equal(used) {
			return nil
		}
		marked = true
		return tx.Connectors().SetConnectionState(ctx, sourceID, userID, store.ConnNeedsReauth, why)
	})
	if err == nil && marked && c.OnLost != nil {
		c.OnLost(sourceID, userID)
	}
}

// tokenRequest posts form to a token endpoint. refused is the server's word when it answers that the
// grant is no good, which is final; any other failure is err, and may pass.
func (c *Client) tokenRequest(ctx context.Context, endpoint string, form url.Values) (ts TokenSet, refused string, err error) {
	if err := c.checkEndpoint(endpoint); err != nil {
		return TokenSet{}, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenSet{}, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.plain().Do(req)
	if err != nil {
		return TokenSet{}, "", fmt.Errorf("mcp: the sign-in server did not answer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return TokenSet{}, "", err
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized:
		if out.Error == "" {
			out.Error = resp.Status
		}
		// The server's own word, kept short: it is shown to people and stored.
		if len(out.Error) > 200 {
			out.Error = out.Error[:200]
		}
		return TokenSet{}, out.Error, nil
	case resp.StatusCode != http.StatusOK:
		return TokenSet{}, "", fmt.Errorf("mcp: the sign-in server answered %s", resp.Status)
	case out.AccessToken == "":
		return TokenSet{}, "", errors.New("mcp: the sign-in server answered without a token")
	}
	ts = TokenSet{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken}
	if out.ExpiresIn > 0 {
		ts.Expiry = c.now().Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	return ts, "", nil
}

// What Availability answers.
const (
	Ready             = "ready"
	ConnectRequired   = "connect_required"
	ReconnectRequired = "reconnect_required"
)

// Availability is whether userID could call src now, as far as what is stored says: Ready on a
// server that asks nobody to sign in or with a connection in use, ConnectRequired with no
// connection, or for nobody, and ReconnectRequired with one the server stopped accepting. It reads
// the store alone and asks the server nothing, so a Ready call can still be refused.
func (c *Client) Availability(ctx context.Context, src *store.ConnectorSource, userID string) (string, error) {
	cfg, err := StoredConfig(src.Config)
	if err != nil {
		return "", err
	}
	if cfg.NoSignIn() {
		return Ready, nil
	}
	if userID == "" {
		return ConnectRequired, nil
	}
	conn, err := c.Store.Connectors().GetConnection(ctx, src.ID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return ConnectRequired, nil
	}
	if err != nil {
		return "", err
	}
	if conn.State != store.ConnConnected {
		return ReconnectRequired, nil
	}
	return Ready, nil
}
