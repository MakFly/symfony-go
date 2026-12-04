package redistransport

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The DSN is read the way Symfony's Connection::fromDsn() reads it:
//
//	redis[s]://[[user]:password@]host[:port][/stream[/group[/consumer]]][?option=value&…]
//	redis[s]:///path/to/redis.sock?stream=…
//
// with the same option names. Each error names the option, never the DSN:
// it may contain a password.

var schemes = []string{"rediss", "redis", "valkeys", "valkey"}

// credentials matches what Symfony's parseDsn() takes as credentials: an
// optional user before a colon, then a password, then "@". A lone
// "secret@host" is a password, not a user.
var credentials = regexp.MustCompile(`^//(?:([^:@]*):)?([^@]*)@`)

// unixSocket matches Symfony's "redis:///path" form: no host, no credentials.
var unixSocket = regexp.MustCompile(`^///[^:@]+$`)

// options lists every option Symfony's Redis transport knows, with whether
// this package supports it. An option that is not in the list is refused
// like Symfony refuses it; a known one this package does not implement is
// refused too, rather than silently ignored.
var options = map[string]bool{
	"stream": true, "group": true, "consumer": true,
	"auto_setup": true, "delete_after_ack": true, "delete_after_reject": true,
	"stream_max_entries": true, "dbindex": true,
	"redeliver_timeout": true, "claim_interval": true,
	"lazy": true, "auth": true, "serializer": true,
	"timeout": true, "read_timeout": true, "retry_interval": true,
	"cluster": true, "ssl": true,
	// Known to Symfony, not supported here.
	"host": false, "port": false, "persistent_id": false,
	"sentinel": false, "redis_sentinel": false, "sentinel_master": false,
}

var supportedSSL = map[string]bool{"verify_peer": true, "verify_peer_name": true, "cafile": true, "peer_name": true}

// parsed is a DSN read into its connection and the transport settings.
type parsed struct {
	conn     connConfig
	settings settings

	tlsSkipVerify, tlsSkipName bool
}

func parseDSN(dsn string) (parsed, error) {
	scheme := ""
	for _, s := range schemes {
		if strings.HasPrefix(dsn, s+":") {
			scheme = s
			break
		}
	}
	if scheme == "" {
		return parsed{}, errors.New(`redistransport: the DSN must start with "redis://" or "rediss://" ("valkey://", "valkeys://")`)
	}
	if strings.Contains(dsn, ",") {
		return parsed{}, errors.New("redistransport: several hosts in the DSN (Redis Cluster) are not supported")
	}
	rest := strings.TrimPrefix(dsn, scheme+":")
	if !strings.HasPrefix(rest, "//") {
		return parsed{}, fmt.Errorf("redistransport: the DSN must start with %q", scheme+"://")
	}
	p := parsed{settings: defaultSettings()}
	p.conn.network = "tcp"
	if scheme == "rediss" || scheme == "valkeys" {
		p.conn.tls = &tls.Config{MinVersion: tls.VersionTLS12}
	}

	var user, pass string
	if unixSocket.MatchString(rest) {
		// redis:///path/to/socket: no credentials, kept literally like PHP
		// does for this form.
	} else if m := credentials.FindStringSubmatch(rest); m != nil {
		var err error
		if user, err = url.PathUnescape(m[1]); err != nil {
			return parsed{}, errors.New("redistransport: the user of the DSN is not correctly URL-encoded")
		}
		if pass, err = url.PathUnescape(m[2]); err != nil {
			return parsed{}, errors.New("redistransport: the password of the DSN is not correctly URL-encoded")
		}
		if user == "default" {
			user = ""
		}
		rest = "//" + rest[len(m[0]):]
	}
	if strings.Contains(rest, "#") {
		return parsed{}, errors.New("redistransport: the DSN must not have a fragment (#)")
	}
	beforeQuery, rawQuery, _ := strings.Cut(rest, "?")

	var path string
	if strings.HasPrefix(beforeQuery, "///") {
		// redis:///var/run/redis.sock: a Unix socket, the stream comes from
		// the options only.
		p.conn.network, p.conn.address = "unix", strings.TrimPrefix(beforeQuery, "//")
	} else {
		authority, rawPath, _ := strings.Cut(strings.TrimPrefix(beforeQuery, "//"), "/")
		host, port := authority, "6379"
		if h, pt, err := net.SplitHostPort(authority); err == nil {
			host, port = h, pt
		} else if strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]") {
			host = strings.Trim(authority, "[]")
		}
		if host == "" {
			return parsed{}, errors.New("redistransport: the DSN has no host")
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return parsed{}, errors.New("redistransport: the port of the DSN is not a number between 1 and 65535")
		}
		p.conn.address = net.JoinHostPort(host, port)
		if p.conn.tls != nil {
			p.conn.tls.ServerName = host
		}
		path = rawPath
	}

	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return parsed{}, errors.New("redistransport: the options of the DSN are malformed")
	}
	auth, hasAuth := "", false
	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := query[name][len(query[name])-1]
		base, sub, isArray := strings.Cut(name, "[")
		if isArray {
			if base != "ssl" || !strings.HasSuffix(sub, "]") {
				return parsed{}, fmt.Errorf("redistransport: the option %q is not supported", name)
			}
			if err := p.ssl(strings.TrimSuffix(sub, "]"), value); err != nil {
				return parsed{}, err
			}
			continue
		}
		supported, known := options[name]
		if !known {
			return parsed{}, fmt.Errorf("redistransport: invalid option %q passed to the Redis transport; the options are %s", name, strings.Join(sortedOptions(), ", "))
		}
		if !supported {
			return parsed{}, fmt.Errorf("redistransport: the option %q is not supported by Symfony Go (no Sentinel, no Cluster, no persistent connection)", name)
		}
		if name == "auth" {
			auth, hasAuth = value, true
			continue
		}
		if err := p.option(name, value); err != nil {
			return parsed{}, err
		}
	}

	// The path names the stream, the group and the consumer, and wins over
	// the options. Symfony does not URL-decode it.
	parts := strings.Split(strings.TrimRight(path, "/"), "/")
	for i, target := range []*string{&p.settings.stream, &p.settings.group, &p.settings.consumer} {
		if i < len(parts) && path != "" {
			*target = parts[i]
		}
	}
	if len(parts) > 3 && path != "" {
		return parsed{}, errors.New("redistransport: the path of the DSN is /stream/group/consumer, it has more parts")
	}

	// Credentials: the auth option wins over the user and password of the
	// DSN, as in Symfony.
	switch {
	case hasAuth:
		p.conn.username, p.conn.password = "", auth
	default:
		p.conn.username, p.conn.password = user, pass
	}
	if p.conn.tls != nil && p.conn.network == "unix" {
		return parsed{}, errors.New("redistransport: TLS over a Unix socket is not supported")
	}
	finishTLS(p.conn.tls, p.tlsSkipVerify, p.tlsSkipName)
	return p, p.settings.validate()
}

func sortedOptions() []string {
	var names []string
	for name, supported := range options {
		if supported {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (p *parsed) option(name, value string) error {
	s := &p.settings
	var err error
	switch name {
	case "stream", "group", "consumer":
		if value == "" {
			return fmt.Errorf("redistransport: %q should be configured, got an empty string", name)
		}
		*map[string]*string{"stream": &s.stream, "group": &s.group, "consumer": &s.consumer}[name] = value
	case "auto_setup":
		s.autoSetup, err = phpBool(name, value)
	case "delete_after_ack":
		s.deleteAfterAck, err = phpBool(name, value)
	case "delete_after_reject":
		s.deleteAfterReject, err = phpBool(name, value)
	case "lazy":
		// The connection is always opened at the first command.
		_, err = phpBool(name, value)
	case "cluster":
		var cluster bool
		if cluster, err = phpBool(name, value); err == nil && cluster {
			err = errors.New("redistransport: Redis Cluster (cluster=true) is not supported")
		}
	case "stream_max_entries":
		var n int64
		if n, err = phpInt(name, value); err == nil && n < 0 {
			err = fmt.Errorf("redistransport: the option %q must not be negative", name)
		}
		s.maxEntries = n
	case "dbindex":
		var n int64
		if n, err = phpInt(name, value); err == nil && (n < 0 || n > math.MaxInt32) {
			err = fmt.Errorf("redistransport: the option %q must be a database number", name)
		}
		p.conn.db = int(n)
	case "redeliver_timeout":
		var n int64
		if n, err = phpInt(name, value); err == nil && (n < 1 || n > math.MaxInt64/int64(time.Second)) {
			err = fmt.Errorf("redistransport: the option %q must be a positive number of seconds", name)
		}
		s.redeliver = time.Duration(n) * time.Second
	case "claim_interval":
		var n int64
		if n, err = phpInt(name, value); err == nil && (n < 0 || n > math.MaxInt64/int64(time.Millisecond)) {
			err = fmt.Errorf("redistransport: the option %q must be a number of milliseconds", name)
		}
		s.claimInterval = time.Duration(n) * time.Millisecond
	case "serializer":
		var n int64
		if n, err = phpInt(name, value); err == nil && n != serializerNone && n != serializerPHP {
			err = fmt.Errorf("redistransport: the option %q must be 0 (none) or 1 (PHP, Symfony's default): igbinary, msgpack and JSON are not supported", name)
		}
		s.phpredisSerializer = int(n)
	case "retry_interval":
		var n int64
		if n, err = phpInt(name, value); err == nil && n != 0 {
			err = fmt.Errorf("redistransport: the option %q is not supported: a broken connection is reopened at the next command", name)
		}
	case "timeout", "read_timeout":
		var d time.Duration
		if d, err = phpSeconds(name, value); err == nil {
			if name == "timeout" {
				p.conn.dialTimeout = d
			} else {
				p.conn.ioTimeout = d
			}
		}
	case "ssl":
		err = errors.New(`redistransport: the option "ssl" takes sub-options: ssl[verify_peer]=0, ssl[cafile]=…`)
	}
	return err
}

func (p *parsed) ssl(name, value string) error {
	if !supportedSSL[name] {
		return fmt.Errorf("redistransport: the option ssl[%s] is not supported; supported: ssl[verify_peer], ssl[verify_peer_name], ssl[cafile], ssl[peer_name]", name)
	}
	if p.conn.tls == nil {
		return fmt.Errorf("redistransport: the option ssl[%s] needs a rediss:// DSN", name)
	}
	cfg := p.conn.tls
	switch name {
	case "verify_peer", "verify_peer_name":
		verify, err := phpBool("ssl["+name+"]", value)
		if err != nil {
			return err
		}
		if name == "verify_peer" {
			p.tlsSkipVerify = !verify
		} else {
			p.tlsSkipName = !verify
		}
	case "peer_name":
		cfg.ServerName = value
	case "cafile":
		pem, err := os.ReadFile(value)
		if err != nil {
			return fmt.Errorf("redistransport: cannot read ssl[cafile]: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return errors.New("redistransport: ssl[cafile] holds no PEM certificate")
		}
		cfg.RootCAs = pool
	}
	return nil
}

// finishTLS applies the verification switches once every ssl[…] option is
// read, whatever their order.
func finishTLS(cfg *tls.Config, skipVerify, skipName bool) {
	if cfg == nil {
		return
	}
	switch {
	case skipVerify:
		cfg.InsecureSkipVerify = true
	case skipName:
		// The chain is verified, the name is not: what PHP does with
		// verify_peer_name=false.
		roots := cfg.RootCAs
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("redistransport: the server sent no certificate")
			}
			intermediates := x509.NewCertPool()
			for _, cert := range state.PeerCertificates[1:] {
				intermediates.AddCert(cert)
			}
			_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates})
			return err
		}
	}
}

// phpBool reads a boolean the way PHP's FILTER_VALIDATE_BOOL does.
func phpBool(name, value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no", "":
		return false, nil
	}
	return false, fmt.Errorf("redistransport: the option %q must be a boolean", name)
}

// phpInt reads an integer the way PHP's FILTER_VALIDATE_INT does.
func phpInt(name, value string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("redistransport: the option %q must be an integer", name)
	}
	return n, nil
}

// phpSeconds reads a float number of seconds; 0 means the default.
func phpSeconds(name, value string) (time.Duration, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || f < 0 || math.IsNaN(f) || f > float64(math.MaxInt64/int64(time.Second)) {
		return 0, fmt.Errorf("redistransport: the option %q must be a number of seconds", name)
	}
	return time.Duration(f * float64(time.Second)), nil
}
