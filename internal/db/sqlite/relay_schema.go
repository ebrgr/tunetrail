package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/cfg"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
	sqlite3 "modernc.org/sqlite"
)

func init() {
	// SQL writes compare endpoint identities consistently.
	sqlite3.MustRegisterDeterministicScalarFunction("tt_relay_canonical", 1,
		func(_ *sqlite3.FunctionContext, values []driver.Value) (driver.Value, error) {
			raw, _ := values[0].(string)
			canonical, _, err := canonicalRelay(raw)
			if err != nil {
				return raw, nil
			}
			return canonical, nil
		})
}

// canonicalRelay normalizes the endpoint while preserving the case of its path.
func canonicalRelay(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return "", "", errors.New("invalid relay endpoint")
	}
	normalized, _, err := relaypolicy.Normalize(strings.ToLower(scheme)+"://"+rest, "placeholder")
	if err != nil {
		return "", "", err
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return "", "", err
	}
	host, err := relaypolicy.CanonicalHost(u.Hostname())
	if err != nil {
		return "", "", err
	}
	port := u.Port()
	defaultPort := "443"
	if u.Scheme == "http" {
		defaultPort = "80"
	}
	if port == "" {
		port = defaultPort
	}
	key, err := normalizeRelayHostPort(net.JoinHostPort(host, port))
	if err != nil {
		return "", "", err
	}
	u.Host = key
	if strings.HasSuffix(key, ":"+defaultPort) {
		u.Host = host
		if strings.Contains(host, ":") {
			u.Host = "[" + host + "]"
		}
	}
	return u.String(), key, nil
}

// normalizeRelayHostPort accepts only a concrete host and numeric port.
func normalizeRelayHostPort(raw string) (string, error) {
	host, port, err := net.SplitHostPort(raw)
	n, portErr := strconv.ParseUint(port, 10, 16)
	host, hostErr := relaypolicy.CanonicalHost(host)
	if err != nil || portErr != nil || n == 0 || hostErr != nil {
		return "", errors.New("invalid relay host and port")
	}
	return net.JoinHostPort(host, strconv.FormatUint(n, 10)), nil
}

// ActivateRelayDelivery lifts startup-dependent pauses before the service accepts requests.
func (s *Sqlite) ActivateRelayDelivery(ctx context.Context) error {
	httpAllowed, privateAllowed := cfg.RelayNetworkPolicy()
	return s.activateRelayDelivery(ctx, httpAllowed, privateAllowed)
}

// activateRelayDelivery rechecks permissions-related pauses when a startup policy enables them.
func (s *Sqlite) activateRelayDelivery(ctx context.Context, httpAllowed, privateAllowed bool) error {
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		// Recover databases initialized by an earlier unpublished build.
		if _, err := tx.ExecContext(ctx, "UPDATE relay_destinations SET pause_class='transient:dns_resolution_failed:',paused_until=unixepoch()+30 WHERE pause_class LIKE 'policy_blocked:dns_resolution_failed:%'"); err != nil {
			return err
		}
		// Saving turns a relay on without approval (ISSUE-268): drafts left by earlier versions are on too,
		// under the same network rules, and relays turned off by the user stay off.
		if _, err := tx.ExecContext(ctx, "UPDATE relay_destinations SET awaiting_approval=0 WHERE awaiting_approval=1 AND pause_class IS NOT '"+relayDisabled+"'"); err != nil {
			return err
		}
		if !httpAllowed && !privateAllowed {
			return nil
		}
		// Global private access covers loopback and link-local (ISSUE-268), not unclassified seed ranges.
		_, err := tx.ExecContext(ctx, `UPDATE relay_destinations SET pause_class=NULL,paused_until=NULL,config_version=config_version+1
			WHERE pause_class='policy_blocked'
			OR (? AND (pause_class LIKE 'policy_blocked:http_not_allowed:%' OR pause_class='policy_blocked:seed_skipped_non_admin:'))
			OR (? AND pause_class LIKE 'policy_blocked:private_network_not_allowed:%')`, httpAllowed, privateAllowed)
		return err
	})
}
