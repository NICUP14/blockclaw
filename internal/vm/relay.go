package vm

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// A virtual machine's exposed port is offered on the host's 127.0.0.1 by
// a relay in the kernel, not by an Incus proxy device. Incus offers a
// virtual machine's port only by address translation (nat=true), and a
// connection the host itself makes to 127.0.0.1 cannot be translated to an
// address on a bridge: the packet keeps its loopback source, which Linux
// does not route off the loopback interface (unless route_localnet is set
// on the bridge, which would let every instance reach the host's loopback
// services), and Incus adds no source translation for it. So the port
// answered nothing on the host. A container's port still goes through a
// proxy device, which Incus serves with a process of its own.

// relayDialTimeout bounds connecting to the instance for one client.
const relayDialTimeout = 10 * time.Second

// Relay listens on the host's 127.0.0.1 at port and passes every
// connection on to the same port of the box's instance, at the
// address it has when the connection comes, so a rebuilt instance with a
// new address is reached all the same. It returns when ctx ends, or at
// once when the port cannot be listened on.
//
// Where Incus cannot run virtual machines, a container stands in for the
// box's (machines.go), whose proxy device offers the port: Relay then
// returns nil at once, so the two never compete for it.
func (m *Manager) Relay(ctx context.Context, box string, port int) error {
	if _, err := m.instanceName(box); err != nil {
		return err
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("%d is not a port", port)
	}
	if vms, err := m.virtualMachines(ctx); err != nil {
		return fmt.Errorf("offering port %d of %s: asking Incus whether it runs virtual machines: %w", port, box, err)
	} else if !vms {
		return nil
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("offering port %d of %s on 127.0.0.1: %w", port, box, err)
	}
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	var open sync.WaitGroup
	defer open.Wait()
	for {
		client, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			listener.Close()
			return fmt.Errorf("offering port %d of %s: %w", port, box, err)
		}
		open.Add(1)
		go func() {
			defer open.Done()
			m.relay(ctx, client, box, port)
		}()
	}
}

// relay passes one client's connection on to the instance and back.
func (m *Manager) relay(ctx context.Context, client net.Conn, box string, port int) {
	defer client.Close()
	address, err := m.Address(ctx, box)
	if err != nil {
		m.log.Debug("a relayed port has no instance to reach", "box", box, "port", port, "err", err)
		return
	}
	dialer := net.Dialer{Timeout: relayDialTimeout}
	upstream, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		m.log.Debug("a relayed port did not answer in the instance", "box", box, "port", port, "err", err)
		return
	}
	defer upstream.Close()
	stop := context.AfterFunc(ctx, func() { client.Close(); upstream.Close() })
	defer stop()

	done := make(chan struct{}, 2)
	pass := func(to, from net.Conn) {
		io.Copy(to, from)
		// Half-close, so the other side sees the end of what was sent
		// and can still answer.
		if half, ok := to.(interface{ CloseWrite() error }); ok {
			half.CloseWrite()
		} else {
			to.Close()
		}
		done <- struct{}{}
	}
	go pass(upstream, client)
	go pass(client, upstream)
	<-done
	<-done
}
