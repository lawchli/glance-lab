package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

func main() {
	if e := run(); e != nil {
		log.Print(e)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "plot", "tags":
			return trainingCommand(os.Args[1], os.Args[2:], os.Stdout, os.Stderr)
		}
	}
	path := flag.String("config", "", "JSON configuration file")
	listen := flag.String("listen", "", "override listen address (default 127.0.0.1:8002)")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Run the collector, or use plot --help and tags --help to inspect training curves.")
		flag.PrintDefaults()
	}
	flag.Parse()
	c, e := loadConfig(*path)
	if e != nil {
		return e
	}
	if *listen != "" {
		c.Listen = *listen
	}
	listener, e := net.Listen("tcp", c.Listen)
	if e != nil {
		return e
	}
	defer listener.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cache := newCache()
	var wg sync.WaitGroup
	for _, loop := range []func(context.Context, Config, *Cache){systemLoop, gpuLoop, tmuxLoop, logsLoop, agentsLoop, tensorboardLoop, trainingLoop, experimentsLoop} {
		wg.Add(1)
		go func() { defer wg.Done(); loop(ctx, c, cache) }()
	}
	server := &http.Server{Handler: handler(cache, c), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = server.Shutdown(shutdown)
	}()
	log.Printf("glance-lab-collector listening on %s", listener.Addr())
	e = server.Serve(listener)
	cancel()
	<-stopped
	wg.Wait()
	if e == http.ErrServerClosed {
		return nil
	}
	return e
}
