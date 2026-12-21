// Command setup provisions only the disposable test/sg stack.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/depau/floox/internal/gateway"
)

func main() {
	clusterOnly := flag.Bool("cluster-only", false, "initialize Couchbase before starting Gateway")
	bootstrap := flag.String("bootstrap", "", "write Gateway bootstrap JSON here")
	flag.Parse()
	c := gateway.Config{
		AdminURL:     envOr("FLOOX_TEST_SG_ADMIN", "http://127.0.0.1:14985"),
		CouchbaseURL: envOr("FLOOX_TEST_CB", "http://127.0.0.1:18095"),
		Username:     "Administrator", Password: envOr("FLOOX_TEST_SG_PASSWORD", "flooxtestcb"),
		Database: envOr("FLOOX_TEST_SG_DB", "neocloud"),
	}
	if *bootstrap != "" {
		body, err := json.MarshalIndent(map[string]any{
			"bootstrap": map[string]any{"server": "couchbase://couchbase", "username": c.Username, "password": c.Password, "use_tls_server": false},
			"api":       map[string]any{"public_interface": "0.0.0.0:4984", "admin_interface": "0.0.0.0:4985", "admin_interface_authentication": true},
			"logging":   map[string]any{"redaction_level": "full"},
		}, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*bootstrap, body, 0600); err != nil {
			log.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var err error
	if *clusterOnly {
		err = gateway.SetupCouchbase(ctx, c)
	} else {
		err = gateway.Setup(ctx, c)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Gateway test setup complete")
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
