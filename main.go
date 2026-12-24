// speedtest6 : test de débit IPv6 auto-hébergé.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var version = "dev"

const usage = `speedtest6 : test de débit IPv6

  speedtest6 serve [options]   lance la page web
  speedtest6 run [--json]      teste la connexion IPv6 de cette machine vers Internet
  speedtest6 version           affiche la version

"speedtest6 serve -h" liste les options.
`

func main() {
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		serve(args)
	case "run":
		runCLI(args)
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var c config
	listen := fs.String("listen", ":8606", "adresse d'écoute")
	fs.BoolVar(&c.allowIPv4, "allow-ipv4", false, "autorise aussi les tests lancés en IPv4")
	fs.BoolVar(&c.noWAN, "no-wan", false, "désactive le test du serveur vers Internet")
	fs.IntVar(&c.maxStreams, "max-streams", 32, "nombre maximal de flux de test simultanés")
	fs.StringVar(&c.wanURL, "wan-url", defaultWANURL, "serveur de mesure pour le test vers Internet")
	_ = fs.Parse(args)

	srv := &http.Server{
		Addr:              *listen,
		Handler:           newServer(c),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Printf("speedtest6 %s écoute sur %s", version, *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func runCLI(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "sortie JSON")
	url := fs.String("wan-url", defaultWANURL, "serveur de mesure")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := newWANTest(*url).run(ctx, func(e event) {
		if !*asJSON && (e.Phase == "down" || e.Phase == "up") {
			label := map[string]string{"down": "Descendant", "up": "Montant"}[e.Phase]
			fmt.Printf("\r\033[K  %-11s %8.1f Mb/s", label, e.Mbps)
		}
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nÉchec du test : %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(res)
		return
	}
	fmt.Printf("\r\033[K")
	if res.IP != "" {
		fmt.Printf("  %-11s %s\n", "Adresse", res.IP)
	}
	fmt.Printf("  %-11s %8.1f ms  (gigue %.1f ms)\n", "Ping", res.Ping, res.Jitter)
	fmt.Printf("  %-11s %8.1f Mb/s  (latence en charge %.0f ms)\n", "Descendant", res.Down, res.DownPing)
	fmt.Printf("  %-11s %8.1f Mb/s  (latence en charge %.0f ms)\n", "Montant", res.Up, res.UpPing)
}
