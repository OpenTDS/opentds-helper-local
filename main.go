// helperapi is a standalone, in-memory build of the OpenTDS test helper API
// (https://github.com/OpenTDS/opentds-helper-apis): every service that can run
// locally, behind one local web server, with its state held in memory and
// exportable to (and loadable from) a file.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"helperapi/internal/api"
	"helperapi/internal/env"
	"helperapi/internal/server"
)

func main() {
	var (
		load     = flag.String("load", "", "a file written by a previous export to load at start-up")
		port     = flag.Int("port", 8080, "the port to serve the API on")
		bind     = flag.String("bind", "127.0.0.1", "the address to listen on (0.0.0.0 for every interface)")
		save     = flag.String("save", "", "a file to export memory to on shutdown (Ctrl+C); 'load' saves back to the -load file")
		every    = flag.Duration("autosave", 0, "also export to the -save file at this interval, e.g. 5m (0 = only on shutdown)")
		baseURL  = flag.String("base-url", "", "the base URL services put in links (default http://<Host header>/v1)")
		rpIDs    = flag.String("passkey-rpids", "", "extra relying-party ids passkey acts for, comma separated (localhost is always allowed)")
		mailDom  = flag.String("mail-domain", "", "the mail domain shown in the documentation (default example.com)")
		region   = flag.String("region", "", "the AWS region the services report (default none)")
		retain   = flag.Int("passkey-retention-days", 30, "days an unused passkey is kept")
		maxPK    = flag.Int("passkey-max-per-key", 100, "passkeys one key may hold")
		hookDays = flag.Int("webhook-retention-days", 30, "days a received webhook event is kept")
		jwtLife  = flag.Int("jwt-max-life", 86400, "the longest a jwt or idp token may last, in seconds (JWT_MAX_LIFE_SECONDS)")
	)
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [-load FILE] [-port N] [options]\n\n", filepath.Base(os.Args[0]))
		fmt.Fprintln(flag.CommandLine.Output(), "Runs the test helper API in memory on http://BIND:PORT/v1.")
		fmt.Fprintln(flag.CommandLine.Output(), "GET /_local/export downloads the memory as a file; POST /_local/import loads one.")
		fmt.Fprintln(flag.CommandLine.Output())
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		// A bare argument is taken as the file to load.
		if *load == "" && flag.NArg() == 1 {
			*load = flag.Arg(0)
		} else {
			flag.Usage()
			os.Exit(2)
		}
	}
	if *save == "load" {
		*save = *load
	}
	if *every > 0 && *save == "" {
		log.Fatal("-autosave needs -save FILE")
	}
	if v := os.Getenv("BUILD_ID"); v != "" {
		api.Build.Build = v
	}

	e := env.New(env.Config{Region: *region, MailDomain: *mailDom, PasskeyRpIds: *rpIDs,
		PasskeyRetentionDays: *retain, PasskeyMaxPerKey: *maxPK, WebhookRetentionDays: *hookDays, JwtMaxLifeSeconds: *jwtLife,
		BaseURL: *baseURL, Port: *port})
	srv := server.New(e)
	if *load != "" {
		if err := srv.LoadFile(*load); err != nil {
			log.Fatalf("cannot load %s: %v", *load, err)
		}
		log.Printf("loaded %s", *load)
	}

	addr := net.JoinHostPort(*bind, strconv.Itoa(*port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("cannot listen on %s: %v", addr, err)
	}
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 30 * time.Second}
	stop := make(chan struct{})
	go srv.Housekeeping(stop)
	if *every > 0 {
		go func() {
			t := time.NewTicker(*every)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					if err := srv.SaveFile(*save); err != nil {
						log.Printf("autosave failed: %v", err)
					}
				}
			}
		}()
	}

	host := *bind
	if host == "0.0.0.0" || host == "::" || host == "" {
		host = "localhost"
	}
	log.Printf("helperapi %s listening on http://%s/v1", api.Build.Version, net.JoinHostPort(host, strconv.Itoa(*port)))
	log.Printf("services: lists names lock webhook totp passkey qr perf recon health (+ discovery); mail, sms, voice and trace are not in this build")

	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	log.Printf("shutting down")
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hs.Shutdown(ctx)
	if *save != "" {
		if err := srv.SaveFile(*save); err != nil {
			log.Printf("could not save %s: %v", *save, err)
			os.Exit(1)
		}
		log.Printf("saved memory to %s", *save)
	}
}
