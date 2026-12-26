package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

func TestSupervisorStateBoundaryDoesNotImplyWorkloadEffects(t *testing.T) {
	constraints := WithSupervisorStateBoundary(map[string]contract.Constraint{
		"attribute_source": Implementation("fixture", "fixture@1"),
	})
	if got := constraints["attribute_source"].Value; got != "fixture" {
		t.Fatalf("attribute_source=%v", got)
	}
	if got := constraints["observation_scope"].Value; got != "native_supervisor_state_only" {
		t.Fatalf("observation_scope=%v", got)
	}
	for _, name := range []string{"workload_readiness_verified", "external_effect_verified"} {
		constraint, ok := constraints[name]
		if !ok || constraint.Value != false || constraint.Basis != "implementation" {
			t.Fatalf("%s=%#v", name, constraint)
		}
	}
}

func TestProbeHealthProjectsStatusAndConfiguredTopLevelFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet {
			t.Errorf("method=%s", request.Method)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"daemon_id":"gateway","cli_version":"1.2.3"}`))
	}))
	defer server.Close()

	//lint:ignore SA1012 ProbeHealth accepts a nil context and this test exercises that
	observation := ProbeHealth(nil, DiagnosticSpec{
		HealthURL:           server.URL,
		HealthIdentityField: "daemon_id",
		HealthVersionField:  "cli_version",
	}, true)
	if observation == nil || observation.State != "healthy" || observation.StatusCode == nil || *observation.StatusCode != http.StatusOK {
		t.Fatalf("observation=%#v", observation)
	}
	if observation.Identity == nil || *observation.Identity != "gateway" || observation.Version == nil || *observation.Version != "1.2.3" {
		t.Fatalf("endpoint fields=%#v", observation)
	}
}

func TestProbeHealthBoundsBodyAndRejectsNonLoopback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte(strings.Repeat("x", MaxHealthBodyBytes+1)))
	}))
	defer server.Close()

	//lint:ignore SA1012 ProbeHealth accepts a nil context and this test exercises that
	tooLarge := ProbeHealth(nil, DiagnosticSpec{HealthURL: server.URL}, true)
	if tooLarge == nil || tooLarge.State != "unavailable" || tooLarge.StatusCode == nil {
		t.Fatalf("tooLarge=%#v", tooLarge)
	}
	//lint:ignore SA1012 ProbeHealth accepts a nil context and this test exercises that
	remote := ProbeHealth(nil, DiagnosticSpec{HealthURL: "http://example.com/health"}, true)
	if remote == nil || remote.State != "unavailable" {
		t.Fatalf("remote=%#v", remote)
	}
}

func TestProbeHealthDoesNotRequestStoppedService(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		called = true
		response.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	observation := ProbeHealth(contextWithTimeout(t), DiagnosticSpec{HealthURL: server.URL}, false)
	if observation == nil || observation.State != "unavailable" || called {
		t.Fatalf("observation=%#v called=%v", observation, called)
	}
}

func contextWithTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestValidHealthURLRejectsOutOfRangePorts(t *testing.T) {
	for _, bad := range []string{"http://127.0.0.1:0/health", "http://127.0.0.1:65536/health", "http://[::1]:99999/health"} {
		if validHealthURL(bad) {
			t.Fatalf("validHealthURL accepted out-of-range port %q", bad)
		}
	}
	for _, good := range []string{"http://127.0.0.1/health", "http://127.0.0.1:8080/health", "http://[::1]:65535/health"} {
		if !validHealthURL(good) {
			t.Fatalf("validHealthURL rejected valid loopback URL %q", good)
		}
	}
}
