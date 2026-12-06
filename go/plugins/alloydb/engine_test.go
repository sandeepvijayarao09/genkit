// Copyright 2025 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// You may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package alloydb

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"cloud.google.com/go/alloydbconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
)

func TestApplyEngineOptionsConfig(t *testing.T) {

	testCases := []struct {
		name       string
		opts       []Option
		wantErr    bool
		wantIpType IpType
	}{
		{
			name: "valid config with connection pool",
			opts: []Option{
				WithPool(&pgxpool.Pool{}),
				WithDatabase("testdb"),
			},
			wantErr:    false,
			wantIpType: PUBLIC,
		},
		{
			name: "valid config with instance details",
			opts: []Option{
				WithAlloyDBInstance("testproject", "testregion", "testcluster", "testinstance"),
				WithDatabase("testdb"),
			},
			wantErr:    false,
			wantIpType: PUBLIC,
		},
		{
			name: "missing database",
			opts: []Option{
				WithAlloyDBInstance("testproject", "testregion", "testcluster", "testinstance"),
			},
			wantErr:    true,
			wantIpType: PUBLIC,
		},
		{
			name: "missing all connection details",
			opts: []Option{
				WithDatabase("testdb"),
			},
			wantErr:    true,
			wantIpType: PUBLIC,
		},
		{
			name: "ip type private",
			opts: []Option{
				WithAlloyDBInstance("testproject", "testregion", "testcluster", "testinstance"),
				WithDatabase("testdb"),
				WithIPType(PRIVATE),
			},
			wantErr:    false,
			wantIpType: PRIVATE,
		},
		{
			name: "custom EmailRetriever",
			opts: []Option{
				WithAlloyDBInstance("testproject", "testregion", "testcluster", "testinstance"),
				WithDatabase("testdb"),
			},
			wantErr:    false,
			wantIpType: PUBLIC,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := applyEngineOptions(tc.opts)
			if tc.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				if got, want := cfg.ipType, tc.wantIpType; got != want {
					t.Errorf("ipType = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestGetUser(t *testing.T) {
	testCases := []struct {
		name        string
		cfg         engineConfig
		wantUser    string
		wantIAMAuth bool
		wantErr     bool
	}{
		{
			name: "user and password provided",
			cfg: engineConfig{
				user:     "testuser",
				password: "testpassword",
			},
			wantUser:    "testuser",
			wantIAMAuth: false,
			wantErr:     false,
		},
		{
			name: "iam account email provided",
			cfg: engineConfig{
				iamAccountEmail: "iam@example.com",
			},
			wantUser:    "iam@example.com",
			wantIAMAuth: true,
			wantErr:     false,
		},
		{
			name: "service account email loses its suffix",
			cfg: engineConfig{
				iamAccountEmail: "runner@my-project.iam.gserviceaccount.com",
			},
			wantUser:    "runner@my-project.iam",
			wantIAMAuth: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			user, iamAuth, err := getUser(ctx, tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				if got, want := user, tc.wantUser; got != want {
					t.Errorf("user = %q, want %q", got, want)
				}
				if got, want := iamAuth, tc.wantIAMAuth; got != want {
					t.Errorf("iamAuth = %v, want %v", got, want)
				}
			}
		})
	}
}

// unreachablePoolURL points at a port nothing listens on. pgxpool.New does not
// connect, so a pool built from it exists and is open, and every query on it
// fails. That is what the two tests below need: a caller's pool whose state
// they can read after the engine has been through its connect path.
const unreachablePoolURL = "postgres://u:p@127.0.0.1:1/db"

// closedPoolMessage is what pgxpool reports for an operation on a pool that is
// already closed: puddle.ErrClosedPool, which pgxpool returns unwrapped. Match
// on the text rather than the sentinel, which would promote an indirect
// dependency to a direct one for one assertion.
const closedPoolMessage = "closed pool"

// TestNewPostgresEngineLeavesCallerPoolAfterFailedPing covers the release step
// in NewPostgresEngine: the constructor closes what it built when the ping
// fails, and a pool the caller gave it is not its to close.
func TestNewPostgresEngineLeavesCallerPoolAfterFailedPing(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, unreachablePoolURL)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	if _, err := NewPostgresEngine(ctx, WithPool(pool), WithDatabase("db")); err == nil {
		t.Fatal("NewPostgresEngine succeeded against an unreachable database, want an error")
	}
	if err := pool.Ping(ctx); err != nil && strings.Contains(err.Error(), closedPoolMessage) {
		t.Errorf("the failed constructor closed the pool its caller gave it: %v", err)
	}
}

// TestCloseLeavesCallerPool covers the same ownership rule on the Close path,
// for an engine that was built successfully. It needs an AlloyDB-compatible
// PostgreSQL server: set GENKIT_TEST_ALLOYDB_URL to a connection URL for a
// database the test may use.
func TestCloseLeavesCallerPool(t *testing.T) {
	url := os.Getenv("GENKIT_TEST_ALLOYDB_URL")
	if url == "" {
		t.Skip("Skipping: GENKIT_TEST_ALLOYDB_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	engine, err := NewPostgresEngine(ctx, WithPool(pool), WithDatabase("db"))
	if err != nil {
		t.Fatalf("NewPostgresEngine: %v", err)
	}
	engine.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Errorf("the engine closed the pool its caller gave it: %v", err)
	}
}

// TestCloseClosesDialer covers the dialer half of Close. A dialer the engine
// does not close keeps its background certificate refresh running for the life
// of the process, so an engine per request leaks goroutines.
//
// The dialer is built with a static token source so the test neither reads
// application default credentials nor reaches the network: Dial answers a
// closed dialer before it parses the instance URI, and rejects this URI before
// it dials when the dialer is open, so the two outcomes are distinguishable
// offline.
func TestCloseClosesDialer(t *testing.T) {
	ctx := context.Background()
	d, err := alloydbconn.NewDialer(ctx,
		alloydbconn.WithTokenSource(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test"})))
	if err != nil {
		t.Fatalf("alloydbconn.NewDialer: %v", err)
	}
	defer func() { _ = d.Close() }()

	engine := &PostgresEngine{dialer: d}
	engine.Close()

	if _, err := d.Dial(ctx, "not-an-instance-uri"); !errors.Is(err, alloydbconn.ErrDialerClosed) {
		t.Errorf("Dial after engine.Close() = %v, want %v", err, alloydbconn.ErrDialerClosed)
	}
}
