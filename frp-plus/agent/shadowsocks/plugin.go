// Package shadowsocks is a client plugin of frpc: a tunnel with it is a
// Shadowsocks 2022 server (SIP022) whose traffic leaves from this node. The
// original frps only sees an ordinary TCP or UDP tunnel. Message formats and
// checks follow shadowsocks-rust.
package shadowsocks

import (
	"context"
	"errors"
	"io"
	"time"

	libio "github.com/fatedier/golib/io"

	v1 "github.com/fatedier/frp/pkg/config/v1"
	plugin "github.com/fatedier/frp/pkg/plugin/client"
	"github.com/fatedier/frp/pkg/util/log"
	netpkg "github.com/fatedier/frp/pkg/util/net"
	"github.com/fatedier/frp/pkg/util/xlog"
)

const (
	handshakeTimeout = 30 * time.Second
	dialTimeout      = 10 * time.Second
)

func init() {
	plugin.Register(v1.PluginShadowsocks, New)
}

// Plugin serves one tunnel.
type Plugin struct {
	key    *key
	egress egress
}

func New(c plugin.PluginContext, options v1.ClientPluginOptions) (plugin.Plugin, error) {
	o := options.(*v1.ShadowsocksPluginOptions)
	k, err := newKey(o.Method, o.Password)
	if err != nil {
		return nil, err
	}
	p := &Plugin{key: k, egress: egress{o.Interface, o.IPVersion}}
	// The device may come later, so this is no reason to refuse the tunnel.
	if conn, err := p.egress.listen(); err != nil {
		log.Warnf("shadowsocks tunnel [%s] has no way out yet: %v", c.Name, err)
	} else {
		conn.Close()
	}
	return p, nil
}

// Validate is called while the configuration is read, so a wrong key stops
// frpc from starting instead of failing one tunnel later.
func Validate(o *v1.ShadowsocksPluginOptions) error {
	if o.IPVersion != 0 && o.IPVersion != 4 && o.IPVersion != 6 {
		return errors.New("ipVersion must be 4 or 6")
	}
	_, err := newKey(o.Method, o.Password)
	return err
}

func (p *Plugin) Name() string { return v1.PluginShadowsocks }

// Close leaves open connections alone, as the other plugins do.
func (p *Plugin) Close() error { return nil }

// Handle serves one connection of a TCP tunnel.
func (p *Plugin) Handle(ctx context.Context, info *plugin.ConnectionInfo) {
	defer info.Conn.Close()
	xl := xlog.FromContextSafe(ctx)
	conn := netpkg.WrapReadWriteCloserToConn(info.Conn, info.UnderlyingConn)
	_ = conn.SetReadDeadline(time.Now().Add(handshakeTimeout))
	s, target, err := accept(conn, p.key)
	if err != nil {
		xl.Debugf("shadowsocks request from [%v] refused: %v", info.SrcAddr, err)
		// Ending now would tell a prober how many bytes were read before the
		// check failed. So every failure looks the same: silence until time is up.
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	remote, err := p.egress.dial(ctx, target)
	if err != nil {
		xl.Debugf("shadowsocks connect to [%s] error: %v", target, err)
		return
	}
	libio.Join(remote, s)
}
