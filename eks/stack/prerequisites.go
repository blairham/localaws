// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
)

// CertManagerInstallDocs is where cert-manager's installation is documented,
// which a refusal for its absence points at.
const CertManagerInstallDocs = "https://cert-manager.io/docs/installation/"

// MissingForServices names what the cluster lacks for f's data services as
// an instance that installs nothing cluster-wide: cert-manager, when one of
// them serves TLS (InstallServices would otherwise install it), and the
// coredns ConfigMap in kube-system, which answers the instance's names. It
// reads only, so a caller refuses before anything is changed. Nothing named
// means the instance changes nothing outside its namespace but its own
// shares of what instances share: its CoreDNS section, its Pod Identity
// associations, and its S3 identities in the localaws add-on's gateway.
func MissingForServices(ctx context.Context, c *kube.Client, f *config.File) ([]string, error) {
	var missing []string
	if f.ServicesNeedCA() {
		ok, err := hasCertManager(c)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, "cert-manager (a data service here serves TLS, from a CA cert-manager issues; "+
				"install cert-manager on the cluster first, "+CertManagerInstallDocs+
				", or let the kind-aws provider make the cluster, which installs it)")
		}
	}
	_, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		missing = append(missing, "CoreDNS (no ConfigMap "+kubeSystem+"/"+coreDNS+" to answer the data services' names)")
	case err != nil:
		return nil, fmt.Errorf("reading the coredns ConfigMap: %w", err)
	}
	return missing, nil
}
