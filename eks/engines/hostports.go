// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"context"
	"fmt"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

func newStateSecret(ns string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: StateSecret, Namespace: ns, Labels: maps.Clone(ownLabels)}}
}

// applyHostServices makes each endpoint's NodePort Service: the stand-in
// Service's selector and target port, on the endpoint's NodePort. An
// endpoint the pool had no port for gets none.
func (d *Driver) applyHostServices(ctx context.Context, hps []HostPort) error {
	svcs := d.cs.CoreV1().Services(d.opts.Namespace)
	for _, h := range hps {
		if h.NodePort == 0 || h.StandIn == "" {
			continue
		}
		standIn, err := svcs.Get(ctx, h.StandIn, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("engines: the Service %s stands in for %s: %w", h.StandIn, h.Name, err)
		}
		var target *corev1.ServicePort
		for i, p := range standIn.Spec.Ports {
			if p.Port == h.Port {
				target = &standIn.Spec.Ports[i]
			}
		}
		if target == nil {
			return fmt.Errorf("engines: the Service %s has no port %d for %s", h.StandIn, h.Port, h.Name)
		}
		want := corev1.ServiceSpec{
			Type:     corev1.ServiceTypeNodePort,
			Selector: maps.Clone(standIn.Spec.Selector),
			Ports: []corev1.ServicePort{{
				Name: "engine", Protocol: corev1.ProtocolTCP, Port: h.Port, TargetPort: target.TargetPort,
				NodePort: h.NodePort,
			}},
		}
		have, err := svcs.Get(ctx, h.Service, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			_, err = svcs.Create(ctx, &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: h.Service, Namespace: d.opts.Namespace, Labels: maps.Clone(ownLabels)},
				Spec:       want,
			}, metav1.CreateOptions{FieldManager: FieldManager})
		case err == nil:
			have.Spec.Type, have.Spec.Selector, have.Spec.Ports = want.Type, want.Selector, want.Ports
			_, err = svcs.Update(ctx, have, metav1.UpdateOptions{FieldManager: FieldManager})
		}
		if err != nil {
			return fmt.Errorf("engines: the NodePort Service %s: %w", h.Service, err)
		}
	}
	return nil
}

// sweepHostServices deletes the driver's NodePort Services other than
// keep's: those of deleted engines, and of endpoints an engine no longer
// has (an MSK cluster with fewer brokers).
func (d *Driver) sweepHostServices(ctx context.Context, keep []HostPort) error {
	svcs := d.cs.CoreV1().Services(d.opts.Namespace)
	have, err := svcs.List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(ownLabels).String()})
	if err != nil {
		return fmt.Errorf("engines: listing the NodePort Services: %w", err)
	}
	for _, s := range have.Items {
		if slices.ContainsFunc(keep, func(h HostPort) bool { return h.NodePort != 0 && h.Service == s.Name }) {
			continue
		}
		err := svcs.Delete(ctx, s.Name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("engines: deleting the NodePort Service %s: %w", s.Name, err)
		}
	}
	return nil
}
