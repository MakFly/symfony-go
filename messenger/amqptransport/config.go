package amqptransport

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Defaults of Symfony's Connection, and of this transport where Symfony has
// none.
const (
	// DefaultExchange is the exchange (and queue) of a DSN without one.
	DefaultExchange = "messages"
	// DefaultDelayExchange is Symfony's delay[exchange_name].
	DefaultDelayExchange = "delays"
	// DefaultDelayQueuePattern is Symfony's delay[queue_name_pattern].
	DefaultDelayQueuePattern = "delay_%exchange_name%_%routing_key%_%delay%"
	// DefaultConfirmTimeout is how long Send waits for the broker to confirm
	// a message. Symfony: confirm_timeout (Symfony waits for no confirm at
	// all when it is not set; this transport always does).
	DefaultConfirmTimeout = 10 * time.Second
	// DefaultConnectTimeout bounds the TCP connection and the AMQP handshake.
	// Symfony: connect_timeout.
	DefaultConnectTimeout = 10 * time.Second
	// DefaultHeartbeat is the heartbeat proposed to the broker when the DSN
	// sets none.
	DefaultHeartbeat = 10 * time.Second

	// The delay queues live this long after their messages expire.
	// Symfony: 'x-expires' => $delay + 10000.
	delayQueueGraceMs = 10_000
	// daily_delay_queues adds a day to the lease of a delay queue.
	dailyDelayQueueMs = 24 * 60 * 60 * 1000
	// RabbitMQ refuses a TTL or an expiry above 2^32-1 milliseconds.
	maxExpiryMs = math.MaxUint32
	// The longest delay whose queue can be declared: its x-expires, which
	// adds the grace and possibly a day, must stay within maxExpiryMs.
	maxDelayMs = maxExpiryMs - delayQueueGraceMs - dailyDelayQueueMs
)

// Symfony's Connection::ARGUMENTS_AS_INTEGER: queue arguments PHP turns into
// integers. The others keep the type they have in the DSN: string.
var integerArguments = []string{"x-delay", "x-expires", "x-max-length", "x-max-length-bytes", "x-max-priority", "x-message-ttl", "x-delivery-limit"}

// config is what a DSN says, once checked.
type config struct {
	tls      bool
	host     string
	port     int
	vhost    string
	login    string
	password string

	exchange exchangeConfig
	queues   []queueConfig
	delay    delayConfig

	autoSetup      bool
	heartbeat      time.Duration
	connectTimeout time.Duration
	confirmTimeout time.Duration
	connectionName string
	frameMax       int
	channelMax     uint16

	cacert, cert, key string
	verify            bool
}

type exchangeConfig struct {
	name              string
	kind              string
	defaultRoutingKey string
	arguments         amqp.Table
}

type queueConfig struct {
	name             string
	bindingKeys      []string
	bindingArguments amqp.Table
	arguments        amqp.Table
}

type delayConfig struct {
	exchange  string
	pattern   string
	arguments amqp.Table
	daily     bool
}

// String describes the connection without its credentials.
func (c *config) String() string {
	scheme := "amqp"
	if c.tls {
		scheme = "amqps"
	}
	return fmt.Sprintf("%s://%s/%s (exchange %q)", scheme, net.JoinHostPort(c.host, strconv.Itoa(c.port)), url.PathEscape(c.vhost), c.exchange.name)
}

func (c *config) queueNames() []string {
	names := make([]string, len(c.queues))
	for i, q := range c.queues {
		names[i] = q.name
	}
	return names
}

// The options of Symfony's Connection::AVAILABLE_OPTIONS, and what this
// transport does with them.
var (
	supportedOptions = []string{
		"host", "port", "vhost", "user", "login", "password", "queues", "exchange", "delay", "auto_setup",
		"heartbeat", "connect_timeout", "confirm_timeout", "connection_name", "frame_max", "channel_max",
		"cacert", "cert", "key", "verify",
	}
	unsupportedOptions = map[string]string{
		"retry":         "it is not used by Symfony either",
		"persistent":    "persistent connections are a PHP extension feature",
		"read_timeout":  "the heartbeat detects a dead connection",
		"write_timeout": "the heartbeat detects a dead connection",
		"rpc_timeout":   "it has no equivalent in the Go client",
		"sasl_method":   "only the PLAIN mechanism (user and password) is supported",
	}
	supportedExchangeOptions   = []string{"name", "type", "default_publish_routing_key", "arguments"}
	unsupportedExchangeOptions = []string{"flags", "bindings"}
	supportedQueueOptions      = []string{"binding_keys", "binding_arguments", "arguments"}
	unsupportedQueueOptions    = []string{"flags"}
	supportedDelayOptions      = []string{"exchange_name", "queue_name_pattern", "arguments", "daily_delay_queues"}
)

// parseDSN reads a DSN the way Symfony's Connection::fromDsn does:
//
//	amqp://user:password@host:5672/vhost/exchange?option=value&exchange[type]=direct
//
// The errors never contain the DSN: it holds a password.
func parseDSN(dsn string) (*config, error) {
	scheme, _, found := strings.Cut(dsn, "://")
	if !found {
		return nil, errors.New(`amqptransport: the DSN must look like "amqp://user:password@host:5672/%2f/messages"`)
	}
	c := &config{autoSetup: true, verify: true, connectTimeout: DefaultConnectTimeout, confirmTimeout: DefaultConfirmTimeout, heartbeat: DefaultHeartbeat}
	switch strings.ToLower(scheme) {
	case "amqp":
	case "amqps":
		c.tls = true
	default:
		return nil, fmt.Errorf("amqptransport: the DSN scheme must be amqp:// or amqps://, got %q", scheme)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		// url.Error repeats the URL, password included.
		return nil, errors.New("amqptransport: the DSN is not a valid URL (are the user and the password percent-encoded?)")
	}

	c.host = u.Hostname()
	if c.host == "" {
		c.host = "localhost"
	}
	c.port = 5672
	if c.tls {
		c.port = 5671
	}
	if p := u.Port(); p != "" {
		if c.port, err = parsePort(p); err != nil {
			return nil, err
		}
	}

	// Symfony splits the raw path: "/%2f/messages" is the vhost "/" (decoded)
	// and the exchange "messages" (not decoded).
	rawPath := u.RawPath
	if rawPath == "" {
		rawPath = u.Path
	}
	c.vhost = "/"
	pathExchange := DefaultExchange
	if trimmed := strings.Trim(rawPath, "/"); rawPath != "" {
		parts := strings.Split(trimmed, "/")
		vhost, err := url.PathUnescape(parts[0])
		if err != nil {
			return nil, errors.New("amqptransport: the vhost of the DSN is not correctly percent-encoded")
		}
		// Symfony would pass an empty vhost to the server, which knows none:
		// it is taken here as the default one.
		if vhost != "" {
			c.vhost = vhost
		}
		if len(parts) > 1 {
			pathExchange = parts[1]
		}
	}
	c.exchange.name = pathExchange

	options, err := parsePHPQuery(u.RawQuery)
	if err != nil {
		return nil, err
	}
	if err := c.apply(options); err != nil {
		return nil, err
	}

	// The credentials of the URL win over the options, as in Symfony.
	c.login, c.password = "guest", "guest"
	if v := options.get("login"); v != nil {
		c.login = v.value
	} else if v := options.get("user"); v != nil {
		c.login = v.value
	}
	if v := options.get("password"); v != nil {
		c.password = v.value
	}
	if u.User != nil {
		c.login = u.User.Username()
		if password, set := u.User.Password(); set {
			c.password = password
		}
	}

	// Without queues, Symfony declares one named after the exchange of the
	// path: not after exchange[name].
	if len(c.queues) == 0 && options.get("queues") == nil {
		c.queues = []queueConfig{{name: pathExchange}}
	}
	if c.exchange.kind == "" {
		c.exchange.kind = amqp.ExchangeFanout
		if c.exchange.name == "" {
			c.exchange.kind = amqp.ExchangeDirect
		}
	}
	if c.delay.exchange == "" {
		c.delay.exchange = DefaultDelayExchange
	}
	if c.delay.pattern == "" {
		c.delay.pattern = DefaultDelayQueuePattern
	}
	if !c.tls && (c.cacert != "" || c.cert != "" || c.key != "") {
		return nil, errors.New("amqptransport: the options cacert, cert and key need an amqps:// DSN")
	}
	if (c.cert == "") != (c.key == "") {
		return nil, errors.New("amqptransport: the options cert and key go together")
	}
	return c, nil
}

func parsePort(raw string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("amqptransport: the port %q is not a TCP port", raw)
	}
	return port, nil
}

// apply reads the options of the query string, rejecting those it does not
// know rather than ignoring them.
func (c *config) apply(options *qnode) error {
	for _, name := range options.keys {
		node := options.children[name]
		if reason, ok := unsupportedOptions[name]; ok {
			return fmt.Errorf("amqptransport: the option %q is not supported: %s", name, reason)
		}
		if !slices.Contains(supportedOptions, name) {
			return fmt.Errorf("amqptransport: unknown option %q; supported options: %s", name, strings.Join(sorted(supportedOptions), ", "))
		}
		if node.leaf && node.value == "" && slices.Contains([]string{"heartbeat", "connect_timeout", "confirm_timeout"}, name) {
			continue // Symfony ignores these when empty.
		}
		var err error
		switch name {
		case "host":
			c.host, err = node.str(name)
		case "port":
			var raw string
			if raw, err = node.str(name); err == nil {
				c.port, err = parsePort(raw)
			}
		case "vhost":
			c.vhost, err = node.str(name)
		case "user", "login", "password":
			// Read after the URL, which wins: see parseDSN.
			_, err = node.str(name)
		case "exchange":
			err = c.applyExchange(node)
		case "queues":
			err = c.applyQueues(node)
		case "delay":
			err = c.applyDelay(node)
		case "auto_setup":
			c.autoSetup, err = node.boolean(name)
		case "heartbeat":
			var seconds int
			if seconds, err = node.integer(name, 0, 65535); err == nil && seconds > 0 {
				// 0 means "no heartbeat" for PHP; the Go client then uses the
				// heartbeat the server proposes.
				c.heartbeat = time.Duration(seconds) * time.Second
			} else if err == nil {
				c.heartbeat = 0
			}
		case "connect_timeout":
			c.connectTimeout, err = node.seconds(name)
		case "confirm_timeout":
			c.confirmTimeout, err = node.seconds(name)
		case "connection_name":
			c.connectionName, err = node.str(name)
		case "frame_max":
			c.frameMax, err = node.integer(name, 0, math.MaxInt32)
		case "channel_max":
			var n int
			n, err = node.integer(name, 0, math.MaxUint16)
			c.channelMax = uint16(n)
		case "cacert":
			c.cacert, err = node.str(name)
		case "cert":
			c.cert, err = node.str(name)
		case "key":
			c.key, err = node.str(name)
		case "verify":
			c.verify, err = node.boolean(name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *config) applyExchange(node *qnode) error {
	if node.leaf {
		return errors.New("amqptransport: the option exchange must be an array: exchange[name]=…")
	}
	for _, name := range node.keys {
		child := node.children[name]
		if slices.Contains(unsupportedExchangeOptions, name) {
			return fmt.Errorf("amqptransport: the exchange option %q is not supported", name)
		}
		if !slices.Contains(supportedExchangeOptions, name) {
			return fmt.Errorf("amqptransport: unknown exchange option %q; supported: %s", name, strings.Join(sorted(supportedExchangeOptions), ", "))
		}
		var err error
		switch name {
		case "name":
			c.exchange.name, err = child.str("exchange[name]")
		case "type":
			if c.exchange.kind, err = child.str("exchange[type]"); err == nil && c.exchange.kind == "" {
				err = errors.New("amqptransport: exchange[type] is empty")
			}
		case "default_publish_routing_key":
			c.exchange.defaultRoutingKey, err = child.str("exchange[default_publish_routing_key]")
		case "arguments":
			// Symfony passes the exchange arguments as they are: strings.
			c.exchange.arguments, err = child.table("exchange[arguments]", false)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *config) applyQueues(node *qnode) error {
	if node.leaf {
		return errors.New("amqptransport: the option queues must be an array keyed by queue name: queues[name][binding_keys][0]=…")
	}
	for _, name := range node.keys {
		if name == "" {
			return errors.New("amqptransport: a queue name is empty")
		}
		queue := queueConfig{name: name}
		child := node.children[name]
		// queues[name] alone, with no option, is a queue with defaults.
		if !child.leaf {
			for _, option := range child.keys {
				value := child.children[option]
				if slices.Contains(unsupportedQueueOptions, option) {
					return fmt.Errorf("amqptransport: the queue option %q is not supported", option)
				}
				if !slices.Contains(supportedQueueOptions, option) {
					return fmt.Errorf("amqptransport: unknown queue option %q; supported: %s", option, strings.Join(sorted(supportedQueueOptions), ", "))
				}
				var err error
				switch option {
				case "binding_keys":
					queue.bindingKeys, err = value.list(fmt.Sprintf("queues[%s][binding_keys]", name))
				case "binding_arguments":
					queue.bindingArguments, err = value.table(fmt.Sprintf("queues[%s][binding_arguments]", name), false)
				case "arguments":
					queue.arguments, err = value.table(fmt.Sprintf("queues[%s][arguments]", name), true)
				}
				if err != nil {
					return err
				}
			}
		}
		c.queues = append(c.queues, queue)
	}
	return nil
}

func (c *config) applyDelay(node *qnode) error {
	if node.leaf {
		return errors.New("amqptransport: the option delay must be an array: delay[exchange_name]=…")
	}
	for _, name := range node.keys {
		child := node.children[name]
		if !slices.Contains(supportedDelayOptions, name) {
			return fmt.Errorf("amqptransport: unknown delay option %q; supported: %s", name, strings.Join(sorted(supportedDelayOptions), ", "))
		}
		var err error
		switch name {
		case "exchange_name":
			if c.delay.exchange, err = child.str("delay[exchange_name]"); err == nil && c.delay.exchange == "" {
				err = errors.New("amqptransport: delay[exchange_name] is empty")
			}
		case "queue_name_pattern":
			if c.delay.pattern, err = child.str("delay[queue_name_pattern]"); err == nil && c.delay.pattern == "" {
				err = errors.New("amqptransport: delay[queue_name_pattern] is empty")
			}
		case "arguments":
			// Symfony does not convert these: from a DSN they are strings.
			c.delay.arguments, err = child.table("delay[arguments]", false)
		case "daily_delay_queues":
			c.delay.daily, err = child.boolean("delay[daily_delay_queues]")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func sorted(names []string) []string {
	out := slices.Clone(names)
	sort.Strings(out)
	return out
}

// amqpConfig returns the configuration of the Go client and the URL to dial,
// which holds no credentials: they travel in the SASL configuration.
func (c *config) amqpConfig() (string, amqp.Config, error) {
	scheme := "amqp"
	if c.tls {
		scheme = "amqps"
	}
	properties := amqp.NewConnectionProperties()
	properties.SetClientConnectionName(c.connectionName)
	cfg := amqp.Config{
		SASL:       []amqp.Authentication{&amqp.PlainAuth{Username: c.login, Password: c.password}},
		Vhost:      c.vhost,
		Heartbeat:  c.heartbeat,
		ChannelMax: c.channelMax,
		FrameSize:  c.frameMax,
		Properties: properties,
		Dial:       amqp.DefaultDial(c.connectTimeout),
	}
	if c.tls {
		tlsConfig := &tls.Config{ServerName: c.host, InsecureSkipVerify: !c.verify, MinVersion: tls.VersionTLS12}
		if c.cacert != "" {
			pem, err := os.ReadFile(c.cacert)
			if err != nil {
				return "", cfg, fmt.Errorf("amqptransport: cannot read the CA certificate: %w", err)
			}
			tlsConfig.RootCAs = x509.NewCertPool()
			if !tlsConfig.RootCAs.AppendCertsFromPEM(pem) {
				return "", cfg, fmt.Errorf("amqptransport: the file %s holds no PEM certificate", c.cacert)
			}
		}
		if c.cert != "" {
			pair, err := tls.LoadX509KeyPair(c.cert, c.key)
			if err != nil {
				return "", cfg, fmt.Errorf("amqptransport: cannot load the client certificate: %w", err)
			}
			tlsConfig.Certificates = []tls.Certificate{pair}
		}
		cfg.TLSClientConfig = tlsConfig
	}
	return scheme + "://" + net.JoinHostPort(c.host, strconv.Itoa(c.port)) + "/", cfg, nil
}

// qnode is a value of a query string read the way PHP's parse_str reads it:
// "queues[a][binding_keys][]=x" is a tree of arrays whose keys keep the order
// in which they first appeared.
type qnode struct {
	leaf     bool
	value    string
	keys     []string
	children map[string]*qnode
	next     int // the key "[]" appends with
}

func newArray() *qnode { return &qnode{children: map[string]*qnode{}} }

func (n *qnode) get(key string) *qnode {
	if n == nil || n.leaf {
		return nil
	}
	return n.children[key]
}

func (n *qnode) set(key string, child *qnode) {
	if _, exists := n.children[key]; !exists {
		n.keys = append(n.keys, key)
	}
	n.children[key] = child
	if i, err := strconv.Atoi(key); err == nil && i >= n.next {
		n.next = i + 1
	}
}

// parsePHPQuery parses a query string as PHP's parse_str does, for the keys
// Symfony's options can have. A malformed key is an error rather than
// something silently dropped.
func parsePHPQuery(raw string) (*qnode, error) {
	root := newArray()
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return nil, errors.New("amqptransport: an option name of the DSN is not correctly percent-encoded")
		}
		value, err := url.QueryUnescape(rawValue)
		if err != nil {
			return nil, fmt.Errorf("amqptransport: the value of the option %q is not correctly percent-encoded", key)
		}
		base, rest, _ := strings.Cut(key, "[")
		if base == "" {
			return nil, fmt.Errorf("amqptransport: malformed option name %q", key)
		}
		// PHP turns dots and spaces of a variable name into underscores.
		base = strings.NewReplacer(".", "_", " ", "_").Replace(base)
		path := []string{base}
		if strings.Contains(key, "[") {
			rest = "[" + rest
			for rest != "" {
				if rest[0] != '[' {
					return nil, fmt.Errorf("amqptransport: malformed option name %q", key)
				}
				end := strings.IndexByte(rest, ']')
				if end < 0 {
					return nil, fmt.Errorf("amqptransport: malformed option name %q", key)
				}
				path = append(path, rest[1:end])
				rest = rest[end+1:]
			}
		}
		node := root
		for i, segment := range path {
			if segment == "" && i > 0 {
				segment = strconv.Itoa(node.next)
			}
			if i == len(path)-1 {
				node.set(segment, &qnode{leaf: true, value: value})
				break
			}
			child := node.children[segment]
			if child == nil || child.leaf {
				child = newArray()
				node.set(segment, child)
			}
			node = child
		}
	}
	return root, nil
}

func (n *qnode) str(name string) (string, error) {
	if !n.leaf {
		return "", fmt.Errorf("amqptransport: the option %s must be a single value, not an array", name)
	}
	return n.value, nil
}

// boolean reads a boolean the way PHP's FILTER_VALIDATE_BOOL does.
func (n *qnode) boolean(name string) (bool, error) {
	raw, err := n.str(name)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no", "":
		return false, nil
	}
	return false, fmt.Errorf("amqptransport: the option %s must be a boolean, got %q", name, raw)
}

func (n *qnode) integer(name string, lowest, highest int) (int, error) {
	raw, err := n.str(name)
	if err != nil {
		return 0, err
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value < lowest || value > highest {
		return 0, fmt.Errorf("amqptransport: the option %s must be an integer between %d and %d, got %q", name, lowest, highest, raw)
	}
	return value, nil
}

// seconds reads a number of seconds, possibly fractional, as Symfony's
// timeouts are.
func (n *qnode) seconds(name string) (time.Duration, error) {
	raw, err := n.str(name)
	if err != nil {
		return 0, err
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || value <= 0 || value > 24*3600 || math.IsNaN(value) {
		return 0, fmt.Errorf("amqptransport: the option %s must be a positive number of seconds, got %q", name, raw)
	}
	return time.Duration(value * float64(time.Second)), nil
}

// list reads an array of strings: binding_keys[]=a&binding_keys[]=b.
func (n *qnode) list(name string) ([]string, error) {
	if n.leaf {
		return nil, fmt.Errorf("amqptransport: the option %s must be an array: %s[]=…", name, name)
	}
	out := make([]string, 0, len(n.keys))
	for _, key := range n.keys {
		value, err := n.children[key].str(name + "[" + key + "]")
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

// table reads AMQP arguments. Their values are strings, as PHP reads them
// from a DSN, except — for queues — the arguments Symfony converts to
// integers: the arguments of a queue must be exactly those the other side
// declares it with, types included.
func (n *qnode) table(name string, queueArguments bool) (amqp.Table, error) {
	if n.leaf {
		return nil, fmt.Errorf("amqptransport: the option %s must be an array: %s[x-name]=…", name, name)
	}
	table := amqp.Table{}
	for _, key := range n.keys {
		value, err := n.children[key].str(name + "[" + key + "]")
		if err != nil {
			return nil, err
		}
		if queueArguments && slices.Contains(integerArguments, key) {
			number, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("amqptransport: the queue argument %s must be an integer, got %q", key, value)
			}
			table[key] = number
			continue
		}
		table[key] = value
	}
	return table, nil
}
