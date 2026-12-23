// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode/basic"
)

// fake is a Mode that only has a name.
type fake string

func (f fake) Name() string                                                         { return string(f) }
func (fake) Start(context.Context, reservemode.Host) error                          { return nil }
func (fake) Routes(reservemode.Router)                                              {}
func (fake) APIRoutes() []reservemode.APIRoute                                      { return nil }
func (fake) LimitsInteractive() bool                                                { return false }
func (fake) Decorate(*v1alpha1.NodeReservation, reservemode.Session) map[string]any { return nil }
func (fake) Live(context.Context) ([]v1alpha1.NodeReservation, error)               { return nil, nil }
func (fake) Calendar(context.Context, []string, time.Time, time.Time, string) ([]v1alpha1.NodeReservation, error) {
	return nil, nil
}
func (fake) Mine(context.Context, string) ([]v1alpha1.NodeReservation, error) { return nil, nil }
func (fake) EndRound(context.Context, string, []v1alpha1.NodeReservation, func(context.Context, []v1alpha1.NodeReservation)) error {
	return nil
}
func (fake) Cleared(context.Context, *v1alpha1.NodeReservation, []string) error   { return nil }
func (fake) Round(context.Context, []v1alpha1.NodeReservation)                    {}
func (fake) ListFields(context.Context, []reservemode.ListCluster) map[string]any { return nil }
func (fake) End(context.Context, *v1alpha1.NodeReservation, []string, bool) error { return nil }
func (fake) Release(context.Context, *v1alpha1.NodeReservation, string) error     { return nil }
func (fake) Switch(ctx context.Context, _ string, apply func(context.Context) error) error {
	return apply(ctx)
}

// TestRegistry: the names a registry takes, and how it hands modes out.
func TestRegistry(t *testing.T) {
	for _, bad := range [][]reservemode.Mode{
		{fake("credit"), fake("credit")}, // twice
		{fake("Credit")},
		{fake("")},
		{fake("-credit")},
		{fake("credit-")},
		{fake(strings.Repeat("a", 64))},
	} {
		if _, err := reservemode.NewRegistry(bad...); err == nil {
			t.Errorf("NewRegistry(%v): no error", bad)
		}
	}
	r, err := reservemode.NewRegistry(fake("b"), fake("a"), fake(strings.Repeat("a", 63)))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Names(); !slices.Equal(got, []string{"a", strings.Repeat("a", 63), "b"}) {
		t.Errorf("Names() = %v", got)
	}
	if m, ok := r.Get("a"); !ok || m.Name() != "a" {
		t.Errorf("Get(a) = %v, %v", m, ok)
	}
	if _, ok := r.Get("x"); ok {
		t.Error("Get(x) found one")
	}
	if r.Empty() {
		t.Error("Empty() with three modes")
	}
	empty, err := reservemode.NewRegistry()
	if err != nil || !empty.Empty() || len(empty.Names()) != 0 {
		t.Errorf("NewRegistry() = %v, %v", empty, err)
	}
	var none *reservemode.Registry
	if !none.Empty() {
		t.Error("a nil registry is not empty")
	}
	if _, ok := none.Get("a"); ok {
		t.Error("a nil registry found a mode")
	}
}

// a ServeMux is a Router
var _ reservemode.Router = (*http.ServeMux)(nil)

// TestBuiltin: the built-in mode is basic, once its package is linked in;
// each call makes a new instance.
func TestBuiltin(t *testing.T) {
	a, b := reservemode.Builtin(), reservemode.Builtin()
	if a == nil || a.Name() != basic.Name || a == b {
		t.Fatalf("Builtin() = %v, %v", a, b)
	}
}
