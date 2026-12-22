// Copyright 2024-2025 NetCracker Technology Corporation
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package helper

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestUpdatePGServiceKeepsLabelsOfChartDeployedService(t *testing.T) {
	const namespace = "pgskipper"
	t.Setenv("WATCH_NAMESPACE", namespace)

	chartLabels := map[string]string{
		"app.kubernetes.io/instance":   "pgskipper-services",
		"app.kubernetes.io/managed-by": "Helm",
	}
	service := func(name string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    maps.Clone(chartLabels),
		}}
	}
	kubeClient := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(service("dbaas-postgres-adapter"), service("postgres-operator")).
		Build()
	rm := &ResourceManager{kubeClient: kubeClient, name: "patroni-services", kind: "PatroniServices"}

	if err := rm.UpdatePGService(); err != nil {
		t.Fatalf("UpdatePGService: %v", err)
	}

	get := func(name string) *corev1.Service {
		t.Helper()
		got := &corev1.Service{}
		key := types.NamespacedName{Name: name, Namespace: namespace}
		if err := kubeClient.Get(context.Background(), key, got); err != nil {
			t.Fatalf("get service %s: %v", name, err)
		}
		return got
	}

	adapter := get("dbaas-postgres-adapter")
	if !maps.Equal(adapter.Labels, chartLabels) {
		t.Errorf("chart-deployed service labels = %v, want %v", adapter.Labels, chartLabels)
	}
	if len(adapter.OwnerReferences) != 1 {
		t.Errorf("chart-deployed service owner references = %v, want one", adapter.OwnerReferences)
	}

	operator := get("postgres-operator")
	if got := operator.Labels["app.kubernetes.io/managed-by"]; got != "operator" {
		t.Errorf("operator-managed service managed-by label = %q, want %q", got, "operator")
	}
}

func TestLogPodOutputPrintsLogsAsOneMultilineBlock(t *testing.T) {
	const podLogs = "==============================================================================\n" +
		"Check Installation Patroni                                            | FAIL |\n" +
		"Expected 3 replicas, got 2\n"

	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, podLogs)
	}))
	defer server.Close()

	clientSet, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatalf("create clientset: %v", err)
	}
	rm := &ResourceManager{kubeClientSet: clientSet}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "integration-robot-tests", Namespace: "pgskipper"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "patroni-robot-tests"}}},
	}

	stdout := captureStdout(t, func() { rm.LogPodOutput(pod, TestsPodLogTailLines) })

	if want := "/api/v1/namespaces/pgskipper/pods/integration-robot-tests/log"; gotPath != want {
		t.Errorf("request path = %q, want %q", gotPath, want)
	}
	query, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatalf("parse query %q: %v", gotQuery, err)
	}
	if got := query.Get("container"); got != "patroni-robot-tests" {
		t.Errorf("container query = %q, want %q", got, "patroni-robot-tests")
	}
	if got := query.Get("tailLines"); got != "1000" {
		t.Errorf("tailLines query = %q, want %q", got, "1000")
	}
	if stdout != podLogs {
		t.Errorf("stdout = %q, want %q", stdout, podLogs)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create pipe: %v", err)
	}
	original := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = original }()

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	return string(out)
}
