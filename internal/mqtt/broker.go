package mqtt

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"syscall"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

// Only fixed strings leave this function, never an arbitrary library error.
func brokerError(err error) string {
	var dns *net.DNSError
	var timeout net.Error
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var cert x509.CertificateInvalidError
	var tlsError tls.RecordHeaderError
	var verifyError *tls.CertificateVerificationError
	var rootsError x509.SystemRootsError
	var setupError brokerTLSSetupError
	switch {
	case errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword), errors.Is(err, packets.ErrorRefusedNotAuthorised):
		return "Broker rejected authentication or authorization"
	case errors.Is(err, packets.ErrorRefusedIDRejected):
		return "Broker rejected client ID"
	case errors.Is(err, packets.ErrorRefusedBadProtocolVersion):
		return "Broker rejected MQTT protocol version"
	case errors.Is(err, packets.ErrorRefusedServerUnavailable):
		return "Broker is unavailable"
	case errors.As(err, &dns):
		return "Broker DNS lookup failed"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "Broker connection refused"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "Broker network unreachable"
	case errors.As(err, &setupError):
		return string(setupError)
	case errors.As(err, &authority):
		return "Broker TLS certificate authority is not trusted"
	case errors.As(err, &hostname):
		return "Broker TLS certificate hostname mismatch"
	case errors.As(err, &cert):
		if cert.Reason == x509.Expired {
			if cert.Cert != nil && time.Now().Before(cert.Cert.NotBefore) {
				return "Broker TLS certificate is not yet valid"
			}
			return "Broker TLS certificate has expired"
		}
		return "Broker TLS certificate is invalid"
	case errors.As(err, &rootsError):
		return "Broker TLS system CA certificates unavailable"
	case errors.As(err, &verifyError):
		return "Broker TLS certificate verification failed"
	case errors.As(err, &tlsError):
		return "Broker TLS handshake failed"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "Broker connection timed out"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return "Broker closed the connection"
	default:
		return "Broker connection failed (unknown cause)"
	}
}

// runBroker is the sole retry owner. Paho's automatic reconnect and initial
// retry are disabled so each failed Connect token can provide a diagnostic.
// A new client per attempt also isolates callbacks from old connections.
func runBroker(ctx context.Context, opts *paho.ClientOptions, settings config.MQTT, delay time.Duration, monitor *Monitor,
	connected func(paho.Client), disconnected func(), shutdown func()) {
	last := ""
	defer monitor.brokerStatus(false, "")
	report := func(message, event string) {
		monitor.brokerStatus(false, message)
		if last != message {
			slog.Warn(event, "reason", message, "retry_seconds", int(delay.Seconds()))
		}
		last = message
	}
	pause := func() bool {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	if settings.TLS && settings.TLSInsecureSkipVerify {
		slog.Warn("MQTT TLS certificate verification explicitly disabled; connection is vulnerable to impersonation")
	}
	slog.Info("MQTT broker connection attempt")
	for ctx.Err() == nil {
		lost := make(chan error, 1)
		// Copy options for each attempt; the Paho client owns its copy.
		attempt := *opts
		tlsConfig, err := brokerTLSConfig(settings)
		if err != nil {
			report(brokerError(err), "MQTT TLS configuration failed")
			if !pause() {
				return
			}
			continue
		}
		if tlsConfig != nil {
			attempt.SetTLSConfig(tlsConfig)
		}
		attempt.SetConnectionLostHandler(func(_ paho.Client, err error) {
			select {
			case lost <- err:
			default:
			}
		})
		client := paho.NewClient(&attempt)
		token := client.Connect()
		// ConnectRetry is false and the dial/handshake timeouts are bounded.
		// Join the in-flight connect before starting another worker.
		<-token.Done()
		if token.Error() != nil {
			if ctx.Err() != nil {
				return
			}
			report(brokerError(token.Error()), "MQTT connection failed")
		} else {
			if ctx.Err() != nil {
				client.Disconnect(300)
				return
			}
			monitor.brokerStatus(true, "")
			slog.Info("MQTT connected")
			last = ""
			connected(client)
			select {
			case <-ctx.Done():
				shutdown()
				disconnected()
				client.Disconnect(300)
				slog.Info("MQTT disconnected")
				return
			case err := <-lost:
				disconnected()
				report(brokerError(err), "MQTT connection lost; reconnecting")
			}
		}
		if !pause() {
			return
		}
	}
}
