// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"
)

// forward is `gateway forward`: every connection to -listen is piped to -to,
// resolved again for each connection, so a Service name keeps following
// its pods. The eks module's S3 stand-in runs it when the cluster's S3 is the
// localaws gateway's, keeping its own Service (names, port, load balancer)
// in front of that gateway.
type forwardConfig struct {
	listen, to string
}

func parseForward(args []string, stderr io.Writer) (forwardConfig, error) {
	fs := flag.NewFlagSet("gateway forward", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c forwardConfig
	fs.StringVar(&c.listen, "listen", "", "address to listen on (required)")
	fs.StringVar(&c.to, "to", "", "HOST:PORT every connection is piped to (required)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	switch {
	case fs.NArg() > 0:
		return c, fmt.Errorf("unexpected arguments %q", fs.Args())
	case c.listen == "" || c.to == "":
		return c, errors.New("forward needs -listen and -to")
	}
	if _, _, err := net.SplitHostPort(c.to); err != nil {
		return c, fmt.Errorf("-to %q: %w", c.to, err)
	}
	return c, nil
}

// runForward serves the forward until ctx ends.
func runForward(ctx context.Context, c forwardConfig, ready func(net.Addr), log *slog.Logger) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", c.listen)
	if err != nil {
		return err
	}
	log.Info("forwarding", "listen", ln.Addr().String(), "to", c.to)
	if ready != nil {
		ready(ln.Addr())
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() }) //nolint:errcheck // shutting down
	defer stop()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Go(func() { pipe(ctx, conn, c.to, log) })
	}
}

// pipe copies both ways between conn and a new connection to target, until
// either side is done.
func pipe(ctx context.Context, conn net.Conn, target string, log *slog.Logger) {
	defer func() { _ = conn.Close() }() //nolint:errcheck // done with it
	d := net.Dialer{Timeout: 10 * time.Second}
	up, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		log.Error("forward: dialing", "to", target, "err", err)
		return
	}
	defer func() { _ = up.Close() }() //nolint:errcheck // done with it
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close() //nolint:errcheck // shutting down
		_ = up.Close()   //nolint:errcheck // shutting down
	})
	defer stop()
	done := make(chan struct{}, 2)
	half := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src) //nolint:errcheck // either side ending ends the pipe
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite() //nolint:errcheck // the other way may still be talking
		}
		done <- struct{}{}
	}
	go half(up, conn)
	go half(conn, up)
	<-done
	<-done
}
