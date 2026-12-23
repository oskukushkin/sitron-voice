package voice

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/emiago/diago"
)

type Failure struct {
	Code      string    `json:"code"`
	Stage     string    `json:"stage"`
	SIPStatus int       `json:"sip_status,omitempty"`
	At        time.Time `json:"at"`
}

func RegistrationFailure(stage string, err error) Failure {
	failure := Failure{Code: "registration_unknown", Stage: stage, At: time.Now().UTC().Truncate(time.Second)}
	var response *diago.RegisterResponseError
	var certificate *tls.CertificateVerificationError
	var host x509.HostnameError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var dns *net.DNSError
	var network net.Error
	var operation *net.OpError
	switch {
	case errors.As(err, &response) && response.RegisterRes != nil:
		status := response.RegisterRes.StatusCode
		if status >= 300 && status <= 699 {
			failure.SIPStatus = status
		}
		switch status {
		case 401, 407:
			failure.Code = "sip_auth_rejected"
		case 403:
			failure.Code = "sip_forbidden"
		case 404:
			failure.Code = "sip_target_unknown"
		default:
			failure.Code = "sip_rejected"
		}
	case errors.As(err, &host):
		failure.Code = "tls_hostname"
	case errors.As(err, &certificate):
		failure.Code = "tls_certificate"
	case errors.As(err, &record), errors.As(err, &alert):
		failure.Code = "tls_protocol"
	case errors.As(err, &dns):
		failure.Code = "dns_failed"
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		failure.Code = "network_denied"
	case errors.Is(err, syscall.ECONNREFUSED):
		failure.Code = "tcp_refused"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		failure.Code = "tcp_unreachable"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		failure.Code = "registration_timeout"
	case errors.As(err, &operation):
		failure.Code = "network_failed"
	}
	return failure
}
func (f Failure) valid() bool {
	if f.Stage != "setup" && f.Stage != "register" && f.Stage != "refresh" {
		return false
	}
	if f.At.IsZero() || f.SIPStatus != 0 && (f.SIPStatus < 300 || f.SIPStatus > 699) {
		return false
	}
	switch f.Code {
	case "registration_unknown", "sip_auth_rejected", "sip_forbidden", "sip_target_unknown", "sip_rejected",
		"tls_hostname", "tls_certificate", "tls_protocol", "dns_failed", "network_denied", "tcp_refused",
		"tcp_unreachable", "registration_timeout", "network_failed":
		return true
	}
	return false
}

type FailureStore struct{ Directory string }

func (s FailureStore) Last() *Failure {
	if !filepath.IsAbs(s.Directory) {
		return nil
	}
	path := filepath.Join(s.Directory, "last-failure.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512 || info.Mode().Perm() != 0600 {
		return nil
	}
	body, err := os.ReadFile(path)
	var failure Failure
	if err != nil || json.Unmarshal(body, &failure) != nil || !failure.valid() {
		return nil
	}
	return &failure
}
func (s FailureStore) Save(f Failure) error {
	if !f.valid() || !filepath.IsAbs(s.Directory) {
		return errors.New("invalid diagnostic state")
	}
	file, err := os.CreateTemp(s.Directory, "failure-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(f)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.Directory, "last-failure.json"))
}
func (s FailureStore) Clear() {
	if filepath.IsAbs(s.Directory) {
		_ = os.Remove(filepath.Join(s.Directory, "last-failure.json"))
	}
}
