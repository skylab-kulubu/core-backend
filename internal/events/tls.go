package events

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
)

// TLS to the broker (ADR-0071's 2026-12-04 addendum, docs/integration-events.md
// "TLS"): the broker's certificate comes from the platform's internal CA and
// names the broker by RABBITMQ_HOST. With TLS on, every connection (the
// consumer's and the publishing one) is AMQP over TLS and verifies the
// broker's chain against the CA file and its name against the host; a broker
// that cannot show both is refused like one that is down.
const (
	// TLSEnv turns TLS on with true. Off (the default), plain AMQP.
	TLSEnv = "RABBITMQ_TLS"
	// CACertFileEnv is the PEM file of the CA certificates trusted for the
	// broker. Unset, the system's roots.
	CACertFileEnv = "RABBITMQ_CA_CERT_FILE"
	// DefaultTLSPort is AMQP's over TLS, the port when TLS is on and
	// RABBITMQ_PORT is not set. With TLS on, RABBITMQ_PORT may not be
	// DefaultPort, plain AMQP's.
	DefaultTLSPort = 5671
)

// tlsFromEnv reads TLSEnv and CACertFileEnv into config. On, the CA file is
// read now, so a file that cannot be used stops startup with the variable's
// name; it is read again at every dial, so a CA file replaced in place is
// taken without a restart. On, a port left at plain AMQP's stops startup too:
// a TLS handshake there could never succeed, and core would only keep
// retrying.
func tlsFromEnv(getenv func(string) string, config *Config) error {
	switch raw := strings.TrimSpace(getenv(TLSEnv)); raw {
	case "", "false":
		return nil
	case "true":
		config.TLS = true
	default:
		return fmt.Errorf("%s must be true or false", TLSEnv)
	}
	if strings.TrimSpace(getenv(PortEnv)) == "" {
		config.Port = DefaultTLSPort
	} else if config.Port == DefaultPort {
		return fmt.Errorf("%s=%d is plain AMQP's port; with %s=true leave it unset (%d) or set the broker's TLS port", PortEnv, DefaultPort, TLSEnv, DefaultTLSPort)
	}
	config.CACertFile = strings.TrimSpace(getenv(CACertFileEnv))
	if config.CACertFile == "" {
		return nil
	}
	_, err := readRoots(config.CACertFile)
	return err
}

// readRoots is the pool of the certificates in the PEM file.
func readRoots(file string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(file)
	if err != nil {
		var path *os.PathError
		if errors.As(err, &path) {
			err = path.Err
		}
		return nil, fmt.Errorf("%s: cannot read %s: %w", CACertFileEnv, file, err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s: %s holds no PEM certificate", CACertFileEnv, file)
	}
	return roots, nil
}

// url is the broker's AMQP URI. It never carries the user or the password:
// they go as SASL PLAIN.
func (c Config) url() string {
	if c.TLS {
		return "amqps://" + c.addr() + "/"
	}
	return "amqp://" + c.addr() + "/"
}

// tlsConfig is a new client TLS configuration for one dial (amqp091-go
// writes into the one it is given), nil without TLS: TLS 1.2 at least, the
// broker's chain against the CA file (else the system's roots), its name
// against Host.
func (c Config) tlsConfig() (*tls.Config, error) {
	if !c.TLS {
		return nil, nil
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.Host}
	if c.CACertFile != "" {
		roots, err := readRoots(c.CACertFile)
		if err != nil {
			return nil, err
		}
		config.RootCAs = roots
	}
	return config, nil
}

// transport is the summary's word for the connection.
func (c Config) transport() string {
	if c.TLS {
		return " over TLS"
	}
	return ""
}
