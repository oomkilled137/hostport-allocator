package external_webhooks

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hostportv1alpha1 "github.com/rmb938/hostport-allocator/api/v1alpha1"
)

func newWebhook(t *testing.T, claimPhase hostportv1alpha1.HostPortClaimStatusPhase, claimRef *corev1.ObjectReference) *PodWebhook {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := hostportv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	claim := &hostportv1alpha1.HostPortClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  "tenant-a",
			Name:       "web",
			UID:        types.UID("claim-a"),
			Finalizers: []string{hostportv1alpha1.HostPortFinalizer},
		},
		Spec:   hostportv1alpha1.HostPortClaimSpec{HostPortClassName: "class", HostPortName: "hp"},
		Status: hostportv1alpha1.HostPortClaimStatus{Phase: claimPhase},
	}
	hostPort := &hostportv1alpha1.HostPort{
		ObjectMeta: metav1.ObjectMeta{Name: "hp"},
		Spec:       hostportv1alpha1.HostPortSpec{HostPortClassName: "class", ClaimRef: claimRef},
		Status:     hostportv1alpha1.HostPortStatus{Phase: hostportv1alpha1.HostPortPhaseAllocated, Port: 30080},
	}

	return &PodWebhook{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(claim, hostPort).Build()}
}

func claimPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "tenant-a",
			Name:        "pod",
			Annotations: map[string]string{hostportv1alpha1.HostPortPodAnnotationClaimPrefix + "/http": "web"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:  "app",
			Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}},
		}}},
	}
}

func ownRef() *corev1.ObjectReference {
	return &corev1.ObjectReference{Namespace: "tenant-a", Name: "web", UID: "claim-a"}
}

func TestDefaultHostPortOwnership(t *testing.T) {
	refs := map[string]struct {
		ref     *corev1.ObjectReference
		allowed bool
	}{
		"owned":             {ownRef(), true},
		"unclaimed":         {nil, false},
		"other namespace":   {&corev1.ObjectReference{Namespace: "tenant-b", Name: "web", UID: "claim-b"}, false},
		"recreated claim":   {&corev1.ObjectReference{Namespace: "tenant-a", Name: "web", UID: "old"}, false},
		"other claim in ns": {&corev1.ObjectReference{Namespace: "tenant-a", Name: "api", UID: "claim-c"}, false},
	}

	for _, phase := range []hostportv1alpha1.HostPortClaimStatusPhase{
		hostportv1alpha1.HostPortClaimPhaseBound,
		hostportv1alpha1.HostPortClaimPhaseDeleting,
	} {
		for name, tc := range refs {
			t.Run(string(phase)+"/"+name, func(t *testing.T) {
				pod := claimPod()
				err := newWebhook(t, phase, tc.ref).Default(context.Background(), pod)
				got := pod.Spec.Containers[0].Ports[0].HostPort

				if tc.allowed {
					if err != nil || got != 30080 {
						t.Fatalf("want hostPort 30080, got %d, err %v", got, err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "does not belong to this claim") {
					t.Fatalf("want ownership error, got %v", err)
				}
				if got != 0 {
					t.Fatalf("hostPort %d was set from a HostPort the claim does not own", got)
				}
			})
		}
	}
}

func TestDefaultRejectsUserSetHostPorts(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	ports := []corev1.ContainerPort{{Name: "http", ContainerPort: 8080, HostPort: 22}}

	for name, spec := range map[string]corev1.PodSpec{
		"container":      {Containers: []corev1.Container{{Ports: ports}}},
		"init container": {InitContainers: []corev1.Container{{Ports: ports}}},
		"sidecar":        {InitContainers: []corev1.Container{{Ports: ports, RestartPolicy: &always}}},
	} {
		t.Run(name, func(t *testing.T) {
			pod := &corev1.Pod{Spec: spec}
			err := newWebhook(t, hostportv1alpha1.HostPortClaimPhaseBound, ownRef()).Default(context.Background(), pod)
			if err == nil || !strings.Contains(err.Error(), "host ports cannot be set") {
				t.Fatalf("want host port rejection, got %v", err)
			}
		})
	}

	// a claim must not legitimise a hostPort of the same port name on an init container
	t.Run("init container sharing a claimed port name", func(t *testing.T) {
		pod := claimPod()
		pod.Spec.InitContainers = []corev1.Container{{Ports: ports}}
		err := newWebhook(t, hostportv1alpha1.HostPortClaimPhaseBound, ownRef()).Default(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), "host ports cannot be set") {
			t.Fatalf("want host port rejection, got %v", err)
		}
	})

	t.Run("init container without a hostPort", func(t *testing.T) {
		pod := claimPod()
		pod.Spec.InitContainers = []corev1.Container{{Ports: []corev1.ContainerPort{{ContainerPort: 9090}}}}
		if err := newWebhook(t, hostportv1alpha1.HostPortClaimPhaseBound, ownRef()).Default(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
	})
}
