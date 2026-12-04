package model

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type ProxyType string

const (
	ProxyHTTP          ProxyType = "http"
	ProxySOCKS5        ProxyType = "socks5"
	MaxProxyNameLength           = 100
)

type Proxy struct {
	ID          int64
	Name        string
	Type        ProxyType
	Address     string
	Username    string
	PasswordEnc string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

var (
	ErrProxyName    = errors.New("invalid proxy name")
	ErrProxyType    = errors.New("invalid proxy type")
	ErrProxyAddress = errors.New("invalid proxy address")
)

func ValidProxyType(proxyType ProxyType) bool {
	return proxyType == ProxyHTTP || proxyType == ProxySOCKS5
}

func ValidateProxyAddress(address string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil || strings.TrimSpace(host) == "" {
		return ErrProxyAddress
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return ErrProxyAddress
	}
	return nil
}

func (p Proxy) Validate() error {
	if strings.TrimSpace(p.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(p.Name)) > MaxProxyNameLength {
		return ErrProxyName
	}
	if !ValidProxyType(p.Type) {
		return ErrProxyType
	}
	if err := ValidateProxyAddress(p.Address); err != nil {
		return err
	}
	return nil
}
