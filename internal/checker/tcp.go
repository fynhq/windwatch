package checker

import (
	"context"
	"net"
	"strconv"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	outboundproxy "github.com/fynhq/windwatch/internal/proxy"
)

type tcpChecker struct{}

func (tcpChecker) Type() model.MonitorType {
	return model.MonitorTypeTCP
}

func (tcpChecker) Check(ctx context.Context, request Request) (model.CheckResult, error) {
	monitor := request.Monitor
	if monitor.TCP == nil {
		return failure(model.ErrorKindInvalidConfig, "missing TCP configuration"), nil
	}
	host := monitor.TCP.NormalizedHost()
	address := net.JoinHostPort(host, strconv.Itoa(monitor.TCP.Port))

	dialContext, err := outboundproxy.DialContext(request.Proxy)
	if err != nil {
		return failure(model.ErrorKindInvalidConfig, err.Error()), nil
	}
	start := time.Now()
	connection, err := dialContext(ctx, "tcp", address)
	if err != nil {
		kind, message := classifyError(err)
		return failureAt(kind, message, start), nil
	}
	if err := connection.Close(); err != nil {
		return failureAt(model.ErrorKindNetwork, err.Error(), start), nil
	}
	return model.CheckResult{
		Success:  true,
		Latency:  time.Since(start),
		MetaJSON: "{}",
	}, nil
}
