// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package basic

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// A reservation of part of a machine says its amounts in its spec and in
// ShareAnnotation, so that a writer that does not know the amounts (an
// older console) and drops them does not make it the whole machine.

// shareText: nr's amounts as ShareAnnotation says them ("" when whole).
func shareText(nr *v1alpha1.NodeReservation) string {
	if reservemode.IsWhole(nr) {
		return ""
	}
	a := reservemode.ReservedOf(nr, reservemode.Amount{})
	return fmt.Sprintf("gpu=%d,cpu=%s", a.GPU, coresOf(a.CPU))
}

// syncShare makes nr's ShareAnnotation say its amounts.
func syncShare(nr *v1alpha1.NodeReservation) {
	if t := shareText(nr); t != "" {
		if nr.Annotations == nil {
			nr.Annotations = map[string]string{}
		}
		nr.Annotations[v1alpha1.ShareAnnotation] = t
		return
	}
	delete(nr.Annotations, v1alpha1.ShareAnnotation)
}

// restoreShare puts back amounts a writer that did not know them dropped:
// a spec without amounts whose ShareAnnotation has them. True when it did.
func restoreShare(nr *v1alpha1.NodeReservation) bool {
	t := nr.Annotations[v1alpha1.ShareAnnotation]
	if t == "" || !reservemode.IsWhole(nr) {
		return false
	}
	var gpu *int32
	var cpu *resource.Quantity
	for _, kv := range strings.Split(t, ",") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "gpu":
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 0 {
				return false
			}
			g := int32(n)
			gpu = &g
		case "cpu":
			q, err := resource.ParseQuantity(v)
			if err != nil {
				return false
			}
			cpu = &q
		}
	}
	if gpu == nil || cpu == nil {
		return false
	}
	nr.Spec.GPU, nr.Spec.CPU = gpu, cpu
	return true
}

// shareOf: the share a request asks of n — gpu cards and cpu cores; both
// absent, the whole machine (nil, nil). Cards alone take their share of
// the cores (whole cores, rounded down); cores alone take no cards.
func shareOf(n *corev1.Node, gpu *int, cpu *float64) (*int32, *resource.Quantity, *apiErr) {
	if gpu == nil && cpu == nil {
		return nil, nil, nil
	}
	bad := func(format string, a ...any) (*int32, *resource.Quantity, *apiErr) {
		return nil, nil, badRequest(format, a...)
	}
	c := reservemode.CapacityOf(n)
	var share reservemode.Amount
	if gpu != nil {
		switch g := int64(*gpu); {
		case g < 0:
			return bad("gpu must be 0 or more")
		case g > 0 && c.GPU == 0:
			return bad("node %s has no GPUs", n.Name)
		case g > c.GPU:
			return bad("node %s has %d GPUs", n.Name, c.GPU)
		}
		share.GPU = int64(*gpu)
	}
	switch {
	case cpu != nil:
		share.CPU = int64(math.Round(*cpu * 1000))
		if share.CPU <= 0 || math.IsNaN(*cpu) {
			return bad("cpu must be more than 0 cores")
		}
		if share.CPU > c.CPU {
			return bad("node %s has %s cores", n.Name, coresOf(c.CPU))
		}
	case share.GPU > 0:
		share.CPU = c.CPU * share.GPU / c.GPU / 1000 * 1000
	}
	if share.CPU <= 0 {
		return bad("say how many cores (cpu): %d GPUs take none of node %s's", share.GPU, n.Name)
	}
	g := int32(share.GPU)
	return &g, resource.NewMilliQuantity(share.CPU, resource.DecimalSI), nil
}

// coresOf: millicores as cores.
func coresOf(m int64) string { return strconv.FormatFloat(float64(m)/1000, 'f', -1, 64) }
