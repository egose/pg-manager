package helm_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func templateChart(t *testing.T, flags ...string) ([]byte, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("Helm is required to render the chart")
	}
	args := append([]string{"template", "pg-manager", ".", "--namespace", "tools"}, flags...)
	return exec.Command(helm, args...).CombinedOutput()
}

func renderChart(t *testing.T, flags ...string) map[string][]json.RawMessage {
	t.Helper()
	output, err := templateChart(t, flags...)
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, output)
	}
	manifests := make(map[string][]json.RawMessage)
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(output), 4096)
	for {
		var doc json.RawMessage
		if err := decoder.Decode(&doc); err == io.EOF {
			return manifests
		} else if err != nil {
			t.Fatal(err)
		}
		var typeMeta metav1.TypeMeta
		if err := json.Unmarshal(doc, &typeMeta); err != nil {
			t.Fatal(err)
		}
		manifests[typeMeta.Kind] = append(manifests[typeMeta.Kind], doc)
	}
}

func singleManifest[T any](t *testing.T, manifests map[string][]json.RawMessage, kind string) T {
	t.Helper()
	if len(manifests[kind]) != 1 {
		t.Fatalf("found %d %s manifests, want one", len(manifests[kind]), kind)
	}
	var result T
	if err := json.Unmarshal(manifests[kind][0], &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestInClusterDeployment(t *testing.T) {
	manifests := renderChart(t)
	deployment := singleManifest[appsv1.Deployment](t, manifests, "Deployment")
	account := singleManifest[corev1.ServiceAccount](t, manifests, "ServiceAccount")
	service := singleManifest[corev1.Service](t, manifests, "Service")
	role := singleManifest[rbacv1.Role](t, manifests, "Role")
	binding := singleManifest[rbacv1.RoleBinding](t, manifests, "RoleBinding")
	if len(manifests["NetworkPolicy"]) != 0 || len(manifests["ClusterRoleBinding"]) != 0 {
		t.Fatal("default deployment should not restrict egress or grant cluster-wide permissions")
	}
	if len(manifests["Secret"]) != 0 {
		t.Fatal("in-cluster mode must not create a kubeconfig Secret")
	}
	if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 1 || deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Fatal("deployment upgrades must preserve a single job writer")
	}
	pod := deployment.Spec.Template.Spec
	if pod.ServiceAccountName != account.Name || pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken {
		t.Fatal("in-cluster deployment needs the chart's ServiceAccount token")
	}
	if len(pod.Containers) != 1 {
		t.Fatalf("got %d containers, want one", len(pod.Containers))
	}
	container := pod.Containers[0]
	wantImage := "ghcr.io/egose/pg-manager:" + deployment.Labels["app.kubernetes.io/version"]
	if container.Image != wantImage || len(container.Args) != 0 || len(container.Command) != 0 {
		t.Fatalf("unexpected image or entrypoint overrides: image=%q args=%v command=%v", container.Image, container.Args, container.Command)
	}
	if service.Spec.Type != corev1.ServiceTypeClusterIP || !reflect.DeepEqual(service.Spec.Selector, deployment.Spec.Selector.MatchLabels) ||
		len(service.Spec.Ports) != 1 || service.Spec.Ports[0].TargetPort.StrVal != "http" ||
		len(container.Ports) != 1 || container.Ports[0].Name != "http" || container.Ports[0].ContainerPort != 8080 {
		t.Fatal("the ClusterIP Service must target the deployment's HTTP port")
	}
	if !slices.Contains(container.Env, corev1.EnvVar{Name: "PGMANAGER__IN_CLUSTER", Value: "true"}) {
		t.Fatal("in-cluster mode is not enabled")
	}
	for _, key := range []string{"PGMANAGER__ADMIN_USERNAME", "PGMANAGER__ADMIN_PASSWORD"} {
		if !slices.ContainsFunc(container.Env, func(env corev1.EnvVar) bool {
			return env.Name == key && env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil &&
				env.ValueFrom.SecretKeyRef.Name == "pg-manager-auth" && env.ValueFrom.SecretKeyRef.Key == key
		}) {
			t.Fatalf("missing Secret reference for %s", key)
		}
	}
	wantRules := []rbacv1.PolicyRule{
		{APIGroups: []string{"postgres-operator.crunchydata.com"}, Resources: []string{"postgresclusters"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get", "list"}},
	}
	if role.Namespace != "tools" || !reflect.DeepEqual(role.Rules, wantRules) {
		t.Fatalf("unexpected default role: namespace=%q rules=%v", role.Namespace, role.Rules)
	}
	wantSubjects := []rbacv1.Subject{{Kind: "ServiceAccount", Name: account.Name, Namespace: "tools"}}
	if binding.Namespace != role.Namespace || binding.RoleRef.Kind != "Role" || binding.RoleRef.Name != role.Name || !slices.Equal(binding.Subjects, wantSubjects) {
		t.Fatalf("role binding does not connect the pod to its role: %+v", binding)
	}
}

func TestRoleBindingOutsideReleaseNamespace(t *testing.T) {
	manifests := renderChart(t, "--set", "rbac.namespaces={postgres},rbac.writeVerbs={patch},serviceAccount.create=false,serviceAccount.name=existing")
	role := singleManifest[rbacv1.Role](t, manifests, "Role")
	binding := singleManifest[rbacv1.RoleBinding](t, manifests, "RoleBinding")
	if role.Namespace != "postgres" || len(role.Rules) != 2 || !slices.Equal(role.Rules[0].Verbs, []string{"get", "list", "patch"}) || !slices.Equal(role.Rules[1].Verbs, []string{"get", "list"}) {
		t.Fatalf("requested write verb should only apply to PostgresClusters in the selected namespace: %+v", role)
	}
	wantSubjects := []rbacv1.Subject{{Kind: "ServiceAccount", Name: "existing", Namespace: "tools"}}
	if binding.Namespace != "postgres" || !slices.Equal(binding.Subjects, wantSubjects) || len(manifests["ServiceAccount"]) != 0 {
		t.Fatalf("expected binding to the existing ServiceAccount in the release namespace: %+v", binding)
	}
}

func TestMountedKubeconfigAndJobStore(t *testing.T) {
	manifests := renderChart(t, "--set", "kubeconfig.existingSecret=remote-kubeconfig,persistence.existingClaim=job-history")
	if len(manifests["Secret"]) != 0 {
		t.Fatal("an existing kubeconfig Secret must stay externally managed")
	}
	deployment := singleManifest[appsv1.Deployment](t, manifests, "Deployment")
	pod := deployment.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || len(manifests["RoleBinding"]) != 0 {
		t.Fatal("provided kubeconfig must replace in-cluster credentials")
	}
	container := pod.Containers[0]
	for _, env := range []corev1.EnvVar{
		{Name: "PGMANAGER__IN_CLUSTER", Value: "false"},
		{Name: "PGMANAGER__KUBECONFIG", Value: "/etc/pg-manager/kubeconfig"},
		{Name: "PGMANAGER__JOB_STORE_PATH", Value: "/var/lib/pg-manager/jobs.json"},
	} {
		if !slices.Contains(container.Env, env) {
			t.Fatalf("missing env setting %+v", env)
		}
	}
	wantMounts := []corev1.VolumeMount{
		{Name: "jobs", MountPath: "/var/lib/pg-manager"},
		{Name: "kubeconfig", MountPath: "/etc/pg-manager", ReadOnly: true},
	}
	if !reflect.DeepEqual(container.VolumeMounts, wantMounts) || pod.SecurityContext == nil || pod.SecurityContext.FSGroup == nil || *pod.SecurityContext.FSGroup != 1000 {
		t.Fatal("kubeconfig and job volumes must be mounted at the configured paths with write access for job history")
	}
}

func TestManagedKubeconfig(t *testing.T) {
	const kubeconfig = "apiVersion: v1\nkind: Config\n# {{ example }}\n"
	path := filepath.Join(t.TempDir(), "kubeconfig")
	var previousName string
	for _, content := range []string{kubeconfig, kubeconfig + "# rotated\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		manifests := renderChart(t, "--set-file", "kubeconfig.secretContent="+path)
		secret := singleManifest[corev1.Secret](t, manifests, "Secret")
		if secret.Type != corev1.SecretTypeOpaque || string(secret.Data["kubeconfig"]) != content {
			t.Fatal("the managed Secret must contain the exact kubeconfig bytes")
		}
		if secret.Name == previousName {
			t.Fatal("changed content must get a new Secret name")
		}
		previousName = secret.Name

		deployment := singleManifest[appsv1.Deployment](t, manifests, "Deployment")
		pod := deployment.Spec.Template.Spec
		if len(pod.Volumes) != 1 || pod.Volumes[0].Secret == nil || pod.Volumes[0].Secret.SecretName != secret.Name {
			t.Fatal("the pod must mount the managed Secret for the current kubeconfig")
		}
		if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || len(manifests["RoleBinding"]) != 0 {
			t.Fatal("managed kubeconfig mode must replace in-cluster credentials")
		}
	}
}

func TestKubeconfigSourcesAreMutuallyExclusive(t *testing.T) {
	output, err := templateChart(t, "--set-string", "kubeconfig.existingSecret=remote-kubeconfig,kubeconfig.secretContent=example")
	if err == nil || !bytes.Contains(output, []byte("set only one of kubeconfig.existingSecret and kubeconfig.secretContent")) {
		t.Fatalf("expected Helm to reject conflicting kubeconfig sources: %v\n%s", err, output)
	}
}

func TestNetworkPolicyRequiresExplicitPeers(t *testing.T) {
	manifests := renderChart(t, "--set", "networkPolicy.enabled=true")
	policy := singleManifest[networkingv1.NetworkPolicy](t, manifests, "NetworkPolicy")
	deployment := singleManifest[appsv1.Deployment](t, manifests, "Deployment")
	if !reflect.DeepEqual(policy.Spec.PodSelector.MatchLabels, deployment.Spec.Selector.MatchLabels) || len(policy.Spec.Ingress) != 0 {
		t.Fatal("policy must deny ingress to just this deployment when no peers are configured")
	}
	if len(policy.Spec.Egress) != 1 || len(policy.Spec.Egress[0].To) != 1 ||
		policy.Spec.Egress[0].To[0].PodSelector == nil || policy.Spec.Egress[0].To[0].NamespaceSelector == nil {
		t.Fatal("policy must preserve egress to the configured DNS pods")
	}
}
