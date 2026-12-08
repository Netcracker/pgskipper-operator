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

package deployment

import (
	"testing"

	v1 "github.com/Netcracker/pgskipper-operator/api/apps/v1"
	patroniv1 "github.com/Netcracker/pgskipper-operator/api/patroni/v1"

	corev1 "k8s.io/api/core/v1"
)

const testAtpSecretName = "patroni-core-atp-storage-secret"

func newTestPod() *corev1.Pod {
	return &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "tests"}}}}
}

func envValue(c corev1.Container, name string) (string, bool) {
	for _, e := range c.Env {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

func TestAppendAtpConfigMountsCredentialsAsFiles(t *testing.T) {
	configs := map[string]*atpTestsConfig{
		"core": atpConfigFromCore(&patroniv1.IntegrationTests{
			AtpStorage: &patroniv1.AtpStorage{Provider: "aws", Bucket: "results"},
			AtpReport:  &patroniv1.AtpReport{Enabled: true},
		}),
		"services": atpConfigFromServices(&v1.IntegrationTests{
			AtpStorage: &v1.AtpStorage{Provider: "aws", Bucket: "results"},
			AtpReport:  &v1.AtpReport{Enabled: true},
		}),
	}
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			pod := newTestPod()
			appendAtpConfig(pod, cfg, testAtpSecretName)
			c := pod.Spec.Containers[0]

			for _, e := range c.Env {
				if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
					t.Errorf("env var %s uses secretKeyRef", e.Name)
				}
			}
			if v, _ := envValue(c, "INTEGRATION_TESTS_SECRETS_DIR"); v != AtpSecretsMountPath {
				t.Errorf("INTEGRATION_TESTS_SECRETS_DIR = %q, want %q", v, AtpSecretsMountPath)
			}
			if v, _ := envValue(c, "ATP_REPORT_ENABLED"); v != "true" {
				t.Errorf("ATP_REPORT_ENABLED = %q, want true", v)
			}
			if v, _ := envValue(c, "ATP_STORAGE_BUCKET"); v != "results" {
				t.Errorf("ATP_STORAGE_BUCKET = %q, want results", v)
			}

			if len(pod.Spec.Volumes) != 1 || pod.Spec.Volumes[0].Secret == nil {
				t.Fatalf("expected one secret volume, got %+v", pod.Spec.Volumes)
			}
			vol := pod.Spec.Volumes[0]
			if vol.Secret.SecretName != testAtpSecretName {
				t.Errorf("secret name = %q, want %q", vol.Secret.SecretName, testAtpSecretName)
			}
			paths := map[string]string{}
			for _, item := range vol.Secret.Items {
				paths[item.Key] = item.Path
			}
			if paths["atp-storage-username"] != "ATP_STORAGE_USERNAME" || paths["atp-storage-password"] != "ATP_STORAGE_PASSWORD" {
				t.Errorf("unexpected secret items %v", paths)
			}
			if len(c.VolumeMounts) != 1 || c.VolumeMounts[0].MountPath != AtpSecretsMountPath || !c.VolumeMounts[0].ReadOnly {
				t.Errorf("unexpected volume mounts %+v", c.VolumeMounts)
			}
		})
	}
}

func TestAppendAtpConfigReportDisabled(t *testing.T) {
	pod := newTestPod()
	appendAtpConfig(pod, atpConfigFromCore(&patroniv1.IntegrationTests{
		AtpStorage: &patroniv1.AtpStorage{Provider: "aws"},
	}), testAtpSecretName)
	c := pod.Spec.Containers[0]

	if v, _ := envValue(c, "ATP_REPORT_ENABLED"); v != "false" {
		t.Errorf("ATP_REPORT_ENABLED = %q, want false", v)
	}
	if _, ok := envValue(c, "INTEGRATION_TESTS_SECRETS_DIR"); ok {
		t.Error("INTEGRATION_TESTS_SECRETS_DIR must not be set when the ATP report is disabled")
	}
	if len(pod.Spec.Volumes) != 0 || len(c.VolumeMounts) != 0 {
		t.Errorf("no volumes expected, got %+v / %+v", pod.Spec.Volumes, c.VolumeMounts)
	}
}

func TestAppendAtpConfigNil(t *testing.T) {
	pod := newTestPod()
	appendAtpConfig(pod, atpConfigFromServices(nil), testAtpSecretName)
	if len(pod.Spec.Containers[0].Env) != 0 || len(pod.Spec.Volumes) != 0 {
		t.Errorf("nil tests spec must not change the pod, got %+v", pod.Spec)
	}
}
