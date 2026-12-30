// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
)

// On Kubernetes, everything the pack makes is in one namespace, named for
// it, so Uninstall is that namespace's deletion.
const (
	namespace = "localcloud-aws"
	name      = "gateway"
	// managedBy marks what the pack made, on both backends.
	managedBy = "localcloud"
	labelName = "app.kubernetes.io/name"
	portName  = "http"
	// The annotations on the Deployment record what it was installed with.
	annotationEndpoint = "localcloud.io/aws-endpoint"
	annotationPort     = "localcloud.io/aws-port"
	annotationServices = "localcloud.io/aws-services"
)

// One S3 per cluster: the gateway's S3 auth config is the Secret s3-auth in
// its namespace, mounted as a directory so an update reaches the pod (a
// subPath mount never updates). The pack writes only localaws.json, the
// identity Access hands out; the eks module, sharing this gateway's S3,
// writes its own keys (eks-<namespace>.json, and auth.json, the merged
// config the gateway reads). The data volume is where the gateway keeps
// state on disk.
const (
	s3AuthSecret   = "s3-auth"
	s3AuthVolume   = "s3-auth"
	s3AuthDir      = "/etc/localaws/s3-auth"
	s3AuthKey      = "localaws.json"
	s3AuthMerged   = "auth.json"
	dataVolume     = "data"
	dataDir        = "/var/lib/localaws"
	dataClaim      = "gateway-data"
	s3AuthIdentity = `{"identities":[{"name":"localaws","accessKeyId":"` + credential +
		`","secretAccessKey":"` + credential + `","admin":true}]}`
)

// kube runs the gateway as a Deployment and a NodePort Service.
type kube struct {
	c kubernetes.Interface
	// proxy reaches the gateway through the API server's service proxy;
	// tests replace it, since a fake clientset has no proxy.
	proxy func(ctx context.Context, method, path string, body []byte) ([]byte, int, error)
	// stack is the eks stack, for the engines option (kubeengines.go).
	stack enginesStack
	// extra are labels added to everything it makes: the add-on's owner.
	extra map[string]string
	// ns is the gateway's namespace, and the engines' is ns-engines; empty
	// means the pack's, localcloud-aws (and localcloud-aws-engines).
	ns   string
	poll time.Duration
}

func newKube(ctx context.Context, s cluster.Session) (*kube, error) {
	return newKubeIn(ctx, s, "", nil)
}

// newKubeIn is newKube for the gateway in namespace ns (empty: the pack's),
// with extra labels on everything it makes.
func newKubeIn(ctx context.Context, s cluster.Session, ns string, extra map[string]string) (*kube, error) {
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		return nil, fmt.Errorf("awspack: %w", err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("awspack: %w", err)
	}
	st, err := newEKSStack(cfg)
	if err != nil {
		return nil, fmt.Errorf("awspack: %w", err)
	}
	k := &kube{c: c, poll: time.Second, stack: st, ns: ns, extra: extra}
	k.proxy = k.serviceProxy
	return k, nil
}

// gatewayNS is the gateway's namespace.
func (k *kube) gatewayNS() string {
	if k.ns == "" {
		return namespace
	}
	return k.ns
}

// enginesNS is the engines' namespace. It also names the engines' Roles,
// so two gateways in two namespaces have their own.
func (k *kube) enginesNS() string {
	if k.ns == "" {
		return enginesNamespace
	}
	return k.ns + "-engines"
}

// rbacName names the engines' Roles and RoleBindings.
func (k *kube) rbacName() string {
	if k.ns == "" {
		return enginesRBAC
	}
	return k.enginesNS()
}

func (k *kube) labels() map[string]string {
	l := map[string]string{labelName: name, "app.kubernetes.io/managed-by": managedBy}
	for key, v := range k.extra {
		l[key] = v
	}
	return l
}

func (k *kube) objects(sp spec) (*corev1.Namespace, *appsv1.Deployment, *corev1.Service) {
	gw, labels := k.gatewayNS(), k.labels
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: gw, Labels: labels()}}
	one := int32(1)
	no, yes := false, true
	uid := int64(65532)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: gw, Labels: labels(),
			Annotations: map[string]string{
				annotationEndpoint: sp.Endpoint,
				annotationPort:     strconv.Itoa(sp.Port),
				annotationServices: strings.Join(sp.Services, ","),
				annotationEngines:  strconv.FormatBool(sp.Engines),
			},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{labelName: name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels()},
				Spec: corev1.PodSpec{
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &yes, RunAsUser: &uid, FSGroup: &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Volumes: []corev1.Volume{
						{Name: s3AuthVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: s3AuthSecret, Optional: &yes,
						}}},
						{Name: dataVolume, VolumeSource: dataSource(sp)},
					},
					Containers: []corev1.Container{{
						Name:            name,
						Image:           sp.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args: []string{
							"-listen", ":" + strconv.Itoa(containerPort), "-log-format", "json",
							"-data-dir", dataDir,
							// Open until the eks module, sharing this S3,
							// writes auth.json; from then on it verifies
							// every request (one-way).
							"-auth", "auto", "-auth-config", s3AuthDir + "/" + s3AuthMerged,
						},
						// The services it first starts with. Install changes
						// them at runtime and leaves this alone, so a pod
						// that restarts runs these until the next Install.
						Env:   []corev1.EnvVar{{Name: "LOCALAWS_SERVICES", Value: strings.Join(sp.Services, ",")}},
						Ports: []corev1.ContainerPort{{Name: portName, ContainerPort: containerPort}},
						VolumeMounts: []corev1.VolumeMount{
							{Name: s3AuthVolume, MountPath: s3AuthDir, ReadOnly: true},
							{Name: dataVolume, MountPath: dataDir},
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Path: "/_localaws/health", Port: intstr.FromString(portName),
							}},
							PeriodSeconds: 2,
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
							Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
	if sp.Storage != "" {
		// A ReadWriteOnce claim is one pod's at a time: the old pod goes
		// before the new one starts.
		dep.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	}
	if sp.Engines {
		pod := &dep.Spec.Template.Spec
		pod.ServiceAccountName = serviceAccount
		pod.Containers[0].Args = append(pod.Containers[0].Args, "-engines", "kube",
			"-engines-namespace", k.enginesNS(), "-engines-state-namespace", gw)
		// Only when asked for, so an installation on the defaults keeps
		// its pod's spec (and is not rolled) across this pack's upgrade.
		if sp.HostPorts != "" {
			pod.Containers[0].Args = append(pod.Containers[0].Args, "-engines-host-ports", sp.HostPorts)
		}
		if sp.NodePorts != "" {
			pod.Containers[0].Args = append(pod.Containers[0].Args, "-engines-node-ports", sp.NodePorts)
		}
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: gw, Labels: labels()},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeNodePort,
			Selector: map[string]string{labelName: name},
			Ports: []corev1.ServicePort{{
				Name: portName, Port: containerPort, TargetPort: intstr.FromString(portName),
				NodePort: int32(sp.NodePort), //nolint:gosec // a port, checked to be 1 to 65535
			}},
		},
	}
	return ns, dep, svc
}

func (k *kube) ensure(ctx context.Context, sp spec) error {
	ns, dep, svc := k.objects(sp)
	if err := k.waitNamespaceGone(ctx); err != nil {
		return err
	}
	if _, err := k.c.CoreV1().
		Namespaces().
		Create(ctx, ns, metav1.CreateOptions{}); err != nil &&
		!apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("awspack: namespace %s: %w", ns.Name, err)
	}
	if sp.Engines {
		if err := k.ensureEngines(ctx); err != nil {
			return err
		}
	}
	if err := k.ensureS3Auth(ctx); err != nil {
		return err
	}
	if sp.Storage != "" {
		if err := k.ensureClaim(ctx, sp.Storage); err != nil {
			return err
		}
	}
	if err := k.ensureDeployment(ctx, dep, sp.Image); err != nil {
		return fmt.Errorf("awspack: the gateway's Deployment: %w", err)
	}
	svcs := k.c.CoreV1().Services(ns.Name)
	if old, err := svcs.Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if _, err = svcs.Create(ctx, svc, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("awspack: the gateway's Service: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("awspack: the gateway's Service: %w", err)
	} else if old.Spec.Ports[0].NodePort != svc.Spec.Ports[0].NodePort {
		old.Spec.Ports = svc.Spec.Ports
		if _, err := svcs.Update(ctx, old, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("awspack: the gateway's Service: %w", err)
		}
	}
	if err := k.waitAvailable(ctx); err != nil {
		return err
	}
	if !sp.Engines {
		// Turned off, or never on: the gateway that ran engines is gone.
		return k.removeEngines(ctx)
	}
	return nil
}

// ensureDeployment creates dep, or updates the one there. The annotations
// follow every Install. The pod template changes, and so the pod rolls and
// its state is lost, only for a new image or a change of the engines option
// (its flags and identity): a change of services is the gateway's runtime
// selection, which Install makes next, and rewriting the starting services
// here would roll the pod for it.
func (k *kube) ensureDeployment(ctx context.Context, dep *appsv1.Deployment, image string) error {
	deps := k.c.AppsV1().Deployments(k.gatewayNS())
	old, err := deps.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = deps.Create(ctx, dep, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	// A Deployment from before the option has no annotation: engines off.
	enginesChanged := annotatedEngines(old) != annotatedEngines(dep)
	old.Annotations = dep.Annotations
	if cs := old.Spec.Template.Spec.Containers; len(cs) != 1 || cs[0].Image != image || enginesChanged ||
		!hasVolumes(&old.Spec.Template.Spec) || !sameDataVolume(&old.Spec.Template.Spec, &dep.Spec.Template.Spec) {
		old.Spec.Template.Spec.Containers = dep.Spec.Template.Spec.Containers
		old.Spec.Template.Spec.ServiceAccountName = dep.Spec.Template.Spec.ServiceAccountName
		old.Spec.Template.Spec.Volumes = dep.Spec.Template.Spec.Volumes
		old.Spec.Template.Spec.SecurityContext = dep.Spec.Template.Spec.SecurityContext
	}
	// The strategy rolls no pod; a claim needs Recreate.
	old.Spec.Strategy = dep.Spec.Strategy
	if old.Spec.Strategy.Type == "" {
		old.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType}
	}
	_, err = deps.Update(ctx, old, metav1.UpdateOptions{})
	return err
}

// dataSource is the data volume: sp's claim, or an emptyDir.
func dataSource(sp spec) corev1.VolumeSource {
	if sp.Storage != "" {
		return corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: dataClaim}}
	}
	return corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
}

// sameDataVolume is whether a and b's data volumes are both claims or both
// emptyDirs.
func sameDataVolume(a, b *corev1.PodSpec) bool {
	claim := func(p *corev1.PodSpec) bool {
		for _, v := range p.Volumes {
			if v.Name == dataVolume {
				return v.PersistentVolumeClaim != nil
			}
		}
		return false
	}
	return claim(a) == claim(b)
}

// ensureClaim makes the data volume's claim of size if there is none. A
// claim keeps the size it was made with: growing one is the storage
// class's to allow, and shrinking one is never allowed.
func (k *kube) ensureClaim(ctx context.Context, size string) error {
	q, err := resource.ParseQuantity(size)
	if err != nil {
		return fmt.Errorf("awspack: storage %q: %w", size, err)
	}
	claims := k.c.CoreV1().PersistentVolumeClaims(k.gatewayNS())
	_, err = claims.Create(ctx, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: dataClaim, Namespace: k.gatewayNS(), Labels: k.labels()},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: q}},
		},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("awspack: the claim %s: %w", dataClaim, err)
	}
	return nil
}

// hasVolumes is whether pod has the S3 auth config's directory and the data
// volume mounted, and the gateway keeps its data there: a gateway installed
// by an older pack has none of it, and gets it in one roll.
func hasVolumes(pod *corev1.PodSpec) bool {
	if len(pod.Containers) != 1 || !slices.Contains(pod.Containers[0].Args, "-data-dir") ||
		!slices.Contains(pod.Containers[0].Args, "-auth-config") {
		return false
	}
	mounted := map[string]string{}
	for _, m := range pod.Containers[0].VolumeMounts {
		if m.SubPath == "" {
			mounted[m.Name] = m.MountPath
		}
	}
	var secret, data bool
	for _, v := range pod.Volumes {
		switch v.Name {
		case s3AuthVolume:
			secret = v.Secret != nil && v.Secret.SecretName == s3AuthSecret
		case dataVolume:
			data = true
		}
	}
	return secret && data && mounted[s3AuthVolume] == s3AuthDir && mounted[dataVolume] == dataDir
}

// ensureS3Auth makes the Secret s3-auth if it is missing, and sets its
// localaws.json, the identity Access hands out, leaving every other key
// (the eks module's) as it is.
func (k *kube) ensureS3Auth(ctx context.Context) error {
	secrets := k.c.CoreV1().Secrets(k.gatewayNS())
	s, err := secrets.Get(ctx, s3AuthSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: s3AuthSecret, Namespace: k.gatewayNS(), Labels: k.labels()},
			Data:       map[string][]byte{s3AuthKey: []byte(s3AuthIdentity)},
		}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return k.ensureS3Auth(ctx)
		}
	} else if err == nil && string(s.Data[s3AuthKey]) != s3AuthIdentity {
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		s.Data[s3AuthKey] = []byte(s3AuthIdentity)
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("awspack: the Secret %s: %w", s3AuthSecret, err)
	}
	return nil
}

// annotatedEngines is the engines option d was installed with.
func annotatedEngines(d *appsv1.Deployment) bool {
	on, _ := strconv.ParseBool(d.Annotations[annotationEngines]) //nolint:errcheck // off unless it says true
	return on
}

// waitAvailable returns once the Deployment's newest pod is ready.
func (k *kube) waitAvailable(ctx context.Context) error {
	for {
		d, err := k.c.AppsV1().Deployments(k.gatewayNS()).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("awspack: the gateway's Deployment: %w", err)
		}
		st := d.Status
		if st.ObservedGeneration >= d.Generation && st.UpdatedReplicas >= 1 && st.AvailableReplicas >= 1 &&
			st.Replicas == st.UpdatedReplicas {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("awspack: the gateway's pod never became ready (kubectl -n %s describe deploy %s): %w",
				k.gatewayNS(), name, ctx.Err())
		case <-time.After(k.poll):
		}
	}
}

// waitNamespaceGone waits out a namespace still being deleted, which takes
// no new objects.
func (k *kube) waitNamespaceGone(ctx context.Context) error {
	gw := k.gatewayNS()
	for {
		ns, err := k.c.CoreV1().Namespaces().Get(ctx, gw, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && ns.DeletionTimestamp == nil) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("awspack: namespace %s: %w", gw, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("awspack: namespace %s is still being deleted: %w", gw, ctx.Err())
		case <-time.After(k.poll):
		}
	}
}

func (k *kube) installed(ctx context.Context) (spec, bool, error) {
	gw := k.gatewayNS()
	ns, err := k.c.CoreV1().Namespaces().Get(ctx, gw, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && ns.DeletionTimestamp != nil) {
		return spec{}, false, nil
	}
	if err != nil {
		return spec{}, false, fmt.Errorf("awspack: namespace %s: %w", gw, err)
	}
	d, err := k.c.AppsV1().Deployments(gw).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && d.DeletionTimestamp != nil) {
		return spec{}, false, nil
	}
	if err != nil {
		return spec{}, false, fmt.Errorf("awspack: the gateway's Deployment: %w", err)
	}
	port, _ := strconv.Atoi(d.Annotations[annotationPort]) //nolint:errcheck // zero for an annotation that is not a number
	sp := spec{Endpoint: d.Annotations[annotationEndpoint], Port: port, Engines: annotatedEngines(d)}
	if s := d.Annotations[annotationServices]; s != "" {
		sp.Services = strings.Split(s, ",")
	}
	if cs := d.Spec.Template.Spec.Containers; len(cs) > 0 {
		sp.Image = cs[0].Image
	}
	return sp, true, nil
}

func (k *kube) control(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	return k.proxy(ctx, method, path, body)
}

// serviceProxy reaches the gateway's Service through the API server, so
// control works whatever the host port mapping is.
func (k *kube) serviceProxy(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	req := k.c.CoreV1().RESTClient().Verb(method).
		AbsPath("/api/v1/namespaces", k.gatewayNS(), "services", name+":http", "proxy", path)
	if body != nil {
		req = req.Body(body).SetHeader("Content-Type", "application/json")
	}
	var code int
	data, err := req.Do(ctx).StatusCode(&code).Raw()
	if err != nil && code == 0 {
		return nil, 0, err
	}
	// A refused call still carries the gateway's answer.
	if code == 0 {
		code = http.StatusOK
	}
	return data, code, nil
}

func (k *kube) remove(ctx context.Context) error {
	gw := k.gatewayNS()
	// The namespace's deletion takes it too; deleted first, it is gone
	// at once, so nothing reads the S3 auth config of a gateway being
	// removed.
	err := k.c.CoreV1().Secrets(gw).Delete(ctx, s3AuthSecret, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("awspack: deleting the Secret %s: %w", s3AuthSecret, err)
	}
	fg := metav1.DeletePropagationForeground
	err = k.c.CoreV1().Namespaces().Delete(ctx, gw, metav1.DeleteOptions{PropagationPolicy: &fg})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("awspack: deleting namespace %s: %w", gw, err)
	}
	err = k.waitNamespaceGone(ctx)
	if err != nil {
		return err
	}
	// The fake clientset deletes at once; a real API server finishes when the
	// namespace is gone, which waitNamespaceGone above waited for.
	_, err = k.c.CoreV1().Namespaces().Get(ctx, gw, metav1.GetOptions{})
	if err == nil {
		return errors.New("awspack: namespace " + gw + " is still there")
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	// The gateway is gone, and nothing applies the engines again.
	return k.removeEngines(ctx)
}
