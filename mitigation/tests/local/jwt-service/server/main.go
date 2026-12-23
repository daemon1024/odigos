// server is an HTTP service that authenticates requests with
// github.com/golang-jwt/jwt/v5. At v5.2.1 it is vulnerable to CVE-2025-30204:
// parsing splits the untrusted token on '.', so a token made of dots costs
// the server 16 bytes of memory per byte received.
//
//	GET /me     Authorization: Bearer <token>   200 with the subject, 401 otherwise
//	GET /stats                                  bytes the server has allocated so far
//
// With -reexec-on-usr2 it execs its own binary again, with the same
// arguments, on SIGUSR2: the same PID runs a fresh image.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/golang-jwt/jwt/v5"
)

// Secret is the HS256 key shared with the client. A demo value.
const Secret = "lego-demo-secret"

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	reexec := flag.Bool("reexec-on-usr2", false, "exec this binary again, with the same arguments, on SIGUSR2")
	flag.Parse()
	if *reexec {
		go func() {
			c := make(chan os.Signal, 1)
			signal.Notify(c, syscall.SIGUSR2)
			<-c
			exe, err := os.Executable()
			if err == nil {
				err = syscall.Exec(exe, os.Args, os.Environ())
			}
			log.Fatalf("re-exec: %v", err)
		}()
	}

	http.HandleFunc("/me", handleMe)
	http.HandleFunc("/stats", handleStats)
	log.Printf("jwt-service listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

func handleMe(w http.ResponseWriter, r *http.Request) {
	tokenString := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	token, err := jwt.Parse(tokenString, func(*jwt.Token) (any, error) {
		return []byte(Secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	sub, _ := token.Claims.GetSubject()
	fmt.Fprintf(w, "hello %s\n", sub)
}

func handleStats(w http.ResponseWriter, _ *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Fprintf(w, "%d\n", ms.TotalAlloc)
}
