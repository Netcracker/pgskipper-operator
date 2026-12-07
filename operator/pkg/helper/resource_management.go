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
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	qubershipv1 "github.com/Netcracker/pgskipper-operator/api/apps/v1"
	patroniv1 "github.com/Netcracker/pgskipper-operator/api/patroni/v1"
	"github.com/Netcracker/pgskipper-operator/pkg/util"
	"go.uber.org/zap"
	appsv1 "k8s.io/api/apps/v1"
	k8sauth "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const kubeSysAnnotations = "kubernetes.io"
const customAnnotationsKey = "deployment.netcracker.com/custom-annotations"
const pvcChangedByJobFromAnnotation = "pvc-changed-by-job-from"
const TestsPodLogTailLines = int64(1000)

var (
	pythonServices        = []string{"postgres-backup-daemon"}
	chartDeployedServices = []string{"postgres-exporter", "dbaas-postgres-adapter"}
)

type ResourceManager struct {
	kubeClient    client.Client
	kubeClientSet *kubernetes.Clientset
	name          string
	uid           types.UID
	kind          string
}

func (rm *ResourceManager) GetPostgresServiceCR() (*qubershipv1.PatroniServices, error) {
	cr := &qubershipv1.PatroniServices{}
	if err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: util.GetEnv("RESOURCE_NAME", "patroni-services"), Namespace: namespace,
	}, cr); err != nil {
		if errors.IsNotFound(err) {
			return cr, nil
		}
		logger.Error("Cannot fetch PatroniServices CR", zap.Error(err))
		return cr, err
	}
	return cr, nil
}

func (rm *ResourceManager) GetPatroniCoreCR() (*patroniv1.PatroniCore, error) {
	cr := &patroniv1.PatroniCore{}
	if err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: "patroni-core", Namespace: namespace,
	}, cr); err != nil {
		if errors.IsNotFound(err) || meta.IsNoMatchError(err) {
			logger.Info("Custom Resource patroni-core not found")
			return cr, nil
		}
		logger.Error("Cannot fetch PatroniCore CR", zap.Error(err))
		return nil, err
	}
	return cr, nil
}

func (rm *ResourceManager) GetConfigMap(name string) (*corev1.ConfigMap, error) {
	foundCm := &corev1.ConfigMap{}
	logger.Info(fmt.Sprintf("Start to check if %s cm exists", name))
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: name, Namespace: namespace,
	}, foundCm)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Config map %s is not found", name))
		return nil, err
	} else if err != nil {
		logger.Error(fmt.Sprintf("Failed to get configMap %s", name), zap.Error(err))
		return nil, err
	}
	return foundCm, nil
}

func (rm *ResourceManager) GetService(name string, namespace string) *corev1.Service {
	foundService := &corev1.Service{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{Name: name, Namespace: namespace}, foundService)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Can not read %s k8s service", name))
		return nil

	} else if err != nil {
		return nil
	} else {
		return foundService
	}
}

func (rm *ResourceManager) GetNamespacePodList() (*corev1.PodList, error) {
	logger.Debug("Trying to get all pods in namespace")
	podList := &corev1.PodList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
	}
	if err := rm.kubeClient.List(context.Background(), podList, listOpts...); err != nil {
		logger.Debug("Pods doesn't exist.")
		return nil, err
	}
	return podList, nil
}

func (rm *ResourceManager) GetNamespacePodListBySelectors(selectors map[string]string) (*corev1.PodList, error) {
	logger.Debug("Trying to get all pods in namespace")
	podList := &corev1.PodList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
		client.MatchingLabels(selectors),
	}
	if err := rm.kubeClient.List(context.Background(), podList, listOpts...); err != nil {
		logger.Debug("Pods doesn't exist.")
		return nil, err
	}
	return podList, nil
}

func (rm *ResourceManager) GetDeploymentsByNameRegExp(pattern string) ([]*appsv1.Deployment, error) {
	var resultDeployments []*appsv1.Deployment
	deploymentList := &appsv1.DeploymentList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
	}
	if err := rm.kubeClient.List(context.Background(), deploymentList, listOpts...); err == nil {
		for idx := 0; idx < len(deploymentList.Items); idx++ {
			deployment := &deploymentList.Items[idx]
			if r, e := regexp.MatchString(pattern, deployment.Name); e == nil && r {
				resultDeployments = append(resultDeployments, deployment)
			}
		}
	} else {
		logger.Error(fmt.Sprintf("Can't find deployments by %s", pattern), zap.Error(err))
		return nil, err
	}

	return resultDeployments, nil
}

func (rm *ResourceManager) GetStatefulsetByNameRegExp(pattern string) ([]*appsv1.StatefulSet, error) {
	var resultStatefulSets []*appsv1.StatefulSet
	statefulSetList := &appsv1.StatefulSetList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
	}
	if err := rm.kubeClient.List(context.Background(), statefulSetList, listOpts...); err == nil {
		for idx := 0; idx < len(statefulSetList.Items); idx++ {
			deployment := &statefulSetList.Items[idx]
			if r, e := regexp.MatchString(pattern, deployment.Name); e == nil && r {
				resultStatefulSets = append(resultStatefulSets, deployment)
			}
		}
	} else {
		logger.Error(fmt.Sprintf("Can't find statefulSets by %s", pattern), zap.Error(err))
		return nil, err
	}

	return resultStatefulSets, nil
}

func (rm *ResourceManager) GetStatefulsetCountByNameRegExp(pattern string) (int, error) {
	var count int
	statefulSetList := &appsv1.StatefulSetList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
	}
	if err := rm.kubeClient.List(context.Background(), statefulSetList, listOpts...); err == nil {
		for idx := 0; idx < len(statefulSetList.Items); idx++ {
			deployment := &statefulSetList.Items[idx]
			if r, e := regexp.MatchString(pattern, deployment.Name); e == nil && r {
				count++
			}
		}
	} else {
		logger.Error(fmt.Sprintf("Can't find statefulSets by %s", pattern), zap.Error(err))
		return 0, err
	}

	return count, nil
}

func (rm *ResourceManager) GetPodsByLabel(selectors map[string]string) (corev1.PodList, error) {
	podList := &corev1.PodList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
		client.MatchingLabels(selectors),
	}
	if err := rm.kubeClient.List(context.Background(), podList, listOpts...); err != nil {
		logger.Error("Can not get pods by label", zap.Error(err))
		return *podList, err
	}
	return *podList, nil
}

func (rm *ResourceManager) GetPodByName(name string) (corev1.Pod, error) {
	foundPod := &corev1.Pod{}
	if err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{Name: name, Namespace: namespace}, foundPod); err != nil {
		logger.Error(fmt.Sprintf("cannot get pod by name %s", name), zap.Error(err))
		return *foundPod, err
	}
	return *foundPod, nil
}

func (rm *ResourceManager) IsPodReady(pod corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (rm *ResourceManager) CreatePod(pod *corev1.Pod) error {
	logger.Info(fmt.Sprintf("Creating pod %v", pod.Name))
	pod.OwnerReferences = rm.GetOwnerReferences()
	err := rm.kubeClient.Create(context.TODO(), pod)
	if err != nil {
		logger.Error(fmt.Sprintf("Failed to create Pod %v", pod.Name), zap.Error(err))
		return err
	}
	return nil
}

func (rm *ResourceManager) GetPodLogs(pod *corev1.Pod, container string, tailLines int64) (string, error) {
	opts := &corev1.PodLogOptions{Container: container}
	if tailLines > 0 {
		opts.TailLines = &tailLines
	}
	logs, err := rm.kubeClientSet.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, opts).DoRaw(context.TODO())
	if err != nil {
		return "", err
	}
	return string(logs), nil
}

// LogPodOutput writes the last tailLines lines of every container in the pod
// to the operator log, one entry per line, so the output stays readable in JSON logs.
func (rm *ResourceManager) LogPodOutput(pod *corev1.Pod, tailLines int64) {
	for _, container := range pod.Spec.Containers {
		logs, err := rm.GetPodLogs(pod, container.Name, tailLines)
		if err != nil {
			logger.Error(fmt.Sprintf("Cannot get logs of container %s in pod %s", container.Name, pod.Name), zap.Error(err))
			continue
		}
		logger.Info(fmt.Sprintf("Start of logs of container %s in pod %s (last %d lines)", container.Name, pod.Name, tailLines))
		for _, line := range strings.Split(strings.TrimRight(logs, "\n"), "\n") {
			logger.Info(line, zap.String("pod", pod.Name), zap.String("container", container.Name))
		}
		logger.Info(fmt.Sprintf("End of logs of container %s in pod %s", container.Name, pod.Name))
	}
}

func (rm *ResourceManager) UpdateService(service *corev1.Service) error {
	service.OwnerReferences = rm.GetOwnerReferences()
	err := rm.kubeClient.Update(context.TODO(), service)
	if err != nil {
		logger.Error(fmt.Sprintf("Failed to update service %v", service.Name), zap.Error(err))
		return err
	}
	return nil
}

func (rm *ResourceManager) UpdateDaemonSet(ds *appsv1.DaemonSet) (err error) {
	ds.OwnerReferences = rm.GetOwnerReferences()
	if err := rm.kubeClient.Update(context.TODO(), ds); err != nil {
		return err
	}
	return nil
}

func (rm *ResourceManager) CreateOrUpdateConfigMap(cm *corev1.ConfigMap) (bool, error) {
	return rm.createOrUpdateConfigMap(cm, false)
}

func (rm *ResourceManager) CreateOrUpdateManagedConfigMap(cm *corev1.ConfigMap) (bool, error) {
	return rm.createOrUpdateConfigMap(cm, true)
}

func (rm *ResourceManager) createOrUpdateConfigMap(cm *corev1.ConfigMap, preserveLabels bool) (bool, error) {
	foundCm := &corev1.ConfigMap{}
	logger.Info(fmt.Sprintf("Start to check if %s cm exists", cm.Name))
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: cm.Name, Namespace: cm.Namespace,
	}, foundCm)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s configMap", cm.Name))
		cm.OwnerReferences = rm.GetOwnerReferences()
		cm.Labels = rm.getLabels(cm.ObjectMeta)
		err = rm.kubeClient.Create(context.TODO(), cm)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create configMap %s", cm.Name), zap.Error(err))
			return false, err
		}
	} else {
		if !reflect.DeepEqual(foundCm, cm) || !reflect.DeepEqual(foundCm.Data, cm.Data) {
			logger.Info(fmt.Sprintf("Updating %s k8s cm", cm.Name))
			cm.OwnerReferences = rm.GetOwnerReferences()
			if !preserveLabels {
				cm.Labels = rm.getLabels(cm.ObjectMeta)
			}
			err = rm.kubeClient.Update(context.TODO(), cm)
			if err != nil {
				logger.Error(fmt.Sprintf("Failed to update cm %v", cm.Name), zap.Error(err))
				return false, err
			}
			return true, nil
		}
	}
	return false, nil
}

func (rm *ResourceManager) CreateOrUpdateService(service *corev1.Service) error {
	foundSrv := &corev1.Service{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: service.Name, Namespace: service.Namespace,
	}, foundSrv)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s k8s service", service.Name))
		service.OwnerReferences = rm.GetOwnerReferences()
		service.Labels = rm.getLabels(service.ObjectMeta)
		err = rm.kubeClient.Create(context.TODO(), service)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create service %v", service.Name), zap.Error(err))
			return err
		}
	} else {
		if !reflect.DeepEqual(foundSrv, service) {
			logger.Info(fmt.Sprintf("Updating %s k8s service", service.Name))
			service.OwnerReferences = rm.GetOwnerReferences()
			service.Labels = rm.getLabels(service.ObjectMeta)
			// Service update requires resource version
			service.ResourceVersion = foundSrv.ResourceVersion
			err = rm.kubeClient.Update(context.TODO(), service)
			if err != nil {
				logger.Error(fmt.Sprintf("Failed to update service %v", service.Name), zap.Error(err))
				return err
			}
		}
	}
	return nil
}

// This method performs delete and re-create deployment in case update was failed
func (rm *ResourceManager) CreateOrUpdateDeploymentForce(deployment *appsv1.Deployment, waitStability bool) error {
	if err := rm.CreateOrUpdateDeployment(deployment, waitStability); err != nil {
		logger.Error(fmt.Sprintf("Cannot create deployment %s", deployment.Name), zap.Error(err))

		if err = rm.DeleteDeployment(deployment.Name); err != nil {
			logger.Error(fmt.Sprintf("Cannot delete deployment %s", deployment.Name), zap.Error(err))
		} else {
			if err = rm.WaitTillDeploymentDeleted(deployment); err != nil {
				logger.Error(fmt.Sprintf("Deployment: %s was not deleted in time", deployment.Name), zap.Error(err))
			}
			if err = rm.CreateOrUpdateDeployment(deployment, waitStability); err != nil {
				logger.Error(fmt.Sprintf("Cannot create deployment after delete %s", deployment.Name), zap.Error(err))
			}
		}
		return err
	}
	return nil
}

func (rm *ResourceManager) CreateOrUpdateDeployment(deployment *appsv1.Deployment, waitStability bool) error {
	deploymentBefore, err := rm.FindDeployment(deployment)
	oldGeneration, deplRevision := deployment.Generation, int64(0)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s k8s deployment", deployment.Name))
		deployment.OwnerReferences = rm.GetOwnerReferences()
		deployment.Labels = rm.getLabelsForDeployment(deployment)
		err = rm.kubeClient.Create(context.TODO(), deployment)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create deployment %v", deployment.Name), zap.Error(err))
			return err
		}
	} else {
		copySystemAnnotations(&deploymentBefore.Spec.Template, &deployment.Spec.Template)
		logger.Info(fmt.Sprintf("Updating %s k8s deployment", deployment.Name))
		deployment.OwnerReferences = rm.GetOwnerReferences()
		deployment.Labels = rm.getLabelsForDeployment(deployment)
		err = rm.kubeClient.Update(context.TODO(), deployment)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to update deployment %v", deployment.Name), zap.Error(err))
			return err
		}
	}
	// Wait for patroni and Monitoring-collector deployment stability
	if waitStability {
		deploymentAfter, _ := rm.FindDeployment(deployment)
		depBeforeHash := util.HashJson(deploymentBefore.Spec)
		depAfterHash := util.HashJson(deploymentAfter.Spec)
		if depBeforeHash != depAfterHash {
			logger.Info("Deployment.Spec hash has differences")
			deplRevision++
		} else {
			logger.Info("Deployment.Spec hash has no differences")
		}
		if err := util.WaitForStabilityDepl(*deployment, deplRevision, oldGeneration); err != nil {
			logger.Error(fmt.Sprintf("Failed to wait for stable deployment: %s", deployment.Name), zap.Error(err))
			return err
		}
	}
	return nil
}

func copySystemAnnotations(source, target *corev1.PodTemplateSpec) {
	resAnnotations := target.Annotations
	if resAnnotations == nil {
		resAnnotations = make(map[string]string)
	}

	if copySystemAnnotationsToMap(source.Annotations, resAnnotations) {
		target.Annotations = resAnnotations
	}
}

func copySystemAnnotationsToMap(source, target map[string]string) bool {
	wasModified := false
	for annotationKey, annotationValue := range source {
		if strings.Contains(annotationKey, kubeSysAnnotations) {
			wasModified = true
			target[annotationKey] = annotationValue
		}
	}
	return wasModified
}

func (rm *ResourceManager) CreateOrUpdateStatefulset(statefulSet *appsv1.StatefulSet, waitStability bool) error {

	// Adding label to patroni statefulset for velero backup and restore
	statefulSet.Labels["clone-mode-type"] = "data"

	statefulSetBefore, err := rm.FindStatefulSet(statefulSet)
	oldGeneration, stSetRevision := statefulSet.Generation, statefulSet.Status.CurrentRevision

	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s k8s StatefulSet", statefulSet.Name))
		statefulSet.Labels = rm.getLabels(statefulSet.ObjectMeta)
		statefulSet.OwnerReferences = rm.GetOwnerReferences()
		err = rm.kubeClient.Create(context.TODO(), statefulSet)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create StatefulSet %v", statefulSet.Name), zap.Error(err))
			return err
		}
	} else {
		if !equality.Semantic.DeepEqual(statefulSetBefore.Spec, statefulSet.Spec) {
			logger.Info(fmt.Sprintf("Updating %s k8s StatefulSet", statefulSet.Name))
			err = rm.kubeClient.Delete(context.TODO(), statefulSetBefore)
			if err != nil {
				logger.Error(fmt.Sprintf("Failed to delete StatefulSet %v", statefulSetBefore.Name), zap.Error(err))
				return err
			}
			statefulSet.Labels = rm.getLabels(statefulSet.ObjectMeta)
			statefulSet.OwnerReferences = rm.GetOwnerReferences()
			statefulSet.ResourceVersion = ""
			oldGeneration = 0

			err = rm.kubeClient.Create(context.TODO(), statefulSet)

			statefulSetAfter, _ := rm.FindStatefulSet(statefulSet)
			stSetRevision = statefulSetAfter.Status.CurrentRevision

			if err != nil {
				logger.Error(fmt.Sprintf("Failed to create StatefulSet %v", statefulSet.Name), zap.Error(err))
				return err
			}
		}
	}
	// Wait for patroni and Monitoring-collector deployment stability
	if waitStability {
		stSetAfter, _ := rm.FindStatefulSet(statefulSet)
		stSetBeforeHash := util.HashJson(statefulSetBefore.Spec)
		stSetAfterHash := util.HashJson(stSetAfter.Spec)
		if stSetBeforeHash != stSetAfterHash {
			logger.Info("StatefulSet.Spec hash has differences")
			stSetRevision = stSetAfter.Status.CurrentRevision
		} else {
			logger.Info("StatefulSet.Spec hash has no differences")
		}
		if err := util.WaitForStabilityStatefulSet(*statefulSet, stSetRevision, oldGeneration); err != nil {
			logger.Error(fmt.Sprintf("Failed to wait for stable StatefulSet: %s", statefulSet.Name), zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) FindDeployment(deployment *appsv1.Deployment) (*appsv1.Deployment, error) {
	foundDepl := &appsv1.Deployment{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: deployment.Name, Namespace: deployment.Namespace,
	}, foundDepl)
	return foundDepl, err
}

func (rm *ResourceManager) FindStatefulSet(statefulset *appsv1.StatefulSet) (*appsv1.StatefulSet, error) {
	foundStSet := &appsv1.StatefulSet{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: statefulset.Name, Namespace: statefulset.Namespace,
	}, foundStSet)
	return foundStSet, err
}

func pvcStorageSize(pvc *corev1.PersistentVolumeClaim) (resource.Quantity, bool) {
	if pvc.Spec.Resources.Requests == nil {
		return resource.Quantity{}, false
	}
	qty, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	return qty, ok
}

func checkPvcChangedByJobAnnotation(foundPvc, desiredPvc *corev1.PersistentVolumeClaim) (bool, error) {
	if foundPvc.Annotations == nil {
		return false, nil
	}

	previousSize, ok := foundPvc.Annotations[pvcChangedByJobFromAnnotation]
	if !ok {
		return false, nil
	}

	previousQty, err := resource.ParseQuantity(previousSize)
	if err != nil {
		return false, fmt.Errorf("failed to parse previous size: %w", err)
	}

	desiredQty, desiredOk := pvcStorageSize(desiredPvc)
	foundQty, foundOk := pvcStorageSize(foundPvc)
	if desiredOk && foundOk &&
		previousQty.Cmp(desiredQty) == 0 && foundQty.Cmp(desiredQty) != 0 {
		return false, fmt.Errorf(
			"PVC %s was resized by shrink job from %s to %s but desired size is still %s",
			foundPvc.Name, previousSize, foundQty.String(), desiredQty.String(),
		)
	}

	delete(foundPvc.Annotations, pvcChangedByJobFromAnnotation)
	if len(foundPvc.Annotations) == 0 {
		foundPvc.Annotations = nil
	}
	return true, nil
}

func (rm *ResourceManager) CreatePvcIfNotExists(pvc *corev1.PersistentVolumeClaim) error {
	foundPvc := &corev1.PersistentVolumeClaim{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: pvc.Name, Namespace: pvc.Namespace,
	}, foundPvc)
	logger.Info(fmt.Sprintf("Start to check if pvc %s exists", pvc.Name))
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s PVC", pvc.Name))
		err = rm.kubeClient.Create(context.TODO(), pvc)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create pvc %s", pvc.Name), zap.Error(err))
			return err
		}
	} else {
		logger.Info(fmt.Sprintf("PVC %s exists, clearing owner reference and updating annotations...", pvc.Name))
		foundPvc.OwnerReferences = nil
		if pvc.Annotations != nil {
			if foundPvc.Annotations == nil {
				foundPvc.Annotations = make(map[string]string)
			}
			for key, value := range pvc.Annotations {
				foundPvc.Annotations[key] = value
			}
		}

		err := rm.kubeClient.Update(context.TODO(), foundPvc)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to clear Owner Reference for %s", pvc.Name), zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) CreateOrResizePvc(pvc *corev1.PersistentVolumeClaim) (bool, error) {
	foundPvc := &corev1.PersistentVolumeClaim{}
	preparePvcCustomAnnotations(pvc)
	err := rm.kubeClient.Get(
		context.TODO(),
		types.NamespacedName{
			Name:      pvc.Name,
			Namespace: pvc.Namespace,
		},
		foundPvc,
	)

	if errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s PVC", pvc.Name))

		if err := rm.kubeClient.Create(context.TODO(), pvc); err != nil {
			return false, err
		}

		return false, nil
	}

	if err != nil {
		return false, err
	}

	annotationChanged, err := checkPvcChangedByJobAnnotation(foundPvc, pvc)
	if err != nil {
		return false, err
	}

	currentSize := foundPvc.Spec.Resources.Requests[corev1.ResourceStorage]
	desiredSize := pvc.Spec.Resources.Requests[corev1.ResourceStorage]

	resizeInProgress := false
	changed := annotationChanged

	switch desiredSize.Cmp(currentSize) {
	case 1:
		logger.Info(fmt.Sprintf("Expanding PVC %s from %s to %s", pvc.Name, currentSize.String(), desiredSize.String()))

		foundPvc.Spec.Resources.Requests[corev1.ResourceStorage] = desiredSize

		resizeInProgress = true
		changed = true

	case 0:
		capacity := foundPvc.Status.Capacity[corev1.ResourceStorage]

		if !capacity.IsZero() && capacity.Cmp(desiredSize) < 0 {
			logger.Info(fmt.Sprintf("PVC %s resize is still in progress: requested=%s capacity=%s", pvc.Name, desiredSize.String(), capacity.String()))

			resizeInProgress = true
		}

	case -1:
		return false, fmt.Errorf(
			"PVC %s shrinking from %s to %s is not supported",
			pvc.Name,
			currentSize.String(),
			desiredSize.String(),
		)
	}

	// Preserve existing PVC behavior.
	if len(foundPvc.OwnerReferences) > 0 {
		foundPvc.OwnerReferences = nil
		changed = true
	}

	if reconcilePvcCustomAnnotations(foundPvc, pvc) {
		changed = true
	}

	// Nothing in PVC spec/metadata changed.
	// Do not perform unnecessary Kubernetes Update().
	if !changed {
		return resizeInProgress, nil
	}

	if err := rm.kubeClient.Update(context.TODO(), foundPvc); err != nil {
		return false, err
	}

	return resizeInProgress, nil
}

func (rm *ResourceManager) CreateSecretIfNotExists(secret *corev1.Secret) error {
	foundSecret := &corev1.Secret{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: secret.Name, Namespace: secret.Namespace,
	}, foundSecret)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s secret", secret.Name))
		secret.OwnerReferences = rm.GetOwnerReferences()
		secret.Labels = rm.getLabels(secret.ObjectMeta)
		err = rm.kubeClient.Create(context.TODO(), secret)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create secret %s", secret.Name), zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) CreateOrUpdateSecret(secret *corev1.Secret) error {
	foundSecret := &corev1.Secret{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: secret.Name, Namespace: secret.Namespace,
	}, foundSecret)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s secret", secret.Name))
		secret.OwnerReferences = rm.GetOwnerReferences()
		secret.Labels = rm.getLabels(secret.ObjectMeta)
		err = rm.kubeClient.Create(context.TODO(), secret)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create secret %s", secret.Name), zap.Error(err))
			return err
		}
	} else {
		if !reflect.DeepEqual(foundSecret, secret) {
			logger.Info(fmt.Sprintf("Updating %s k8s secret", secret.Name))
			secret.OwnerReferences = rm.GetOwnerReferences()
			secret.Labels = rm.getLabels(secret.ObjectMeta)
			// Service update requires resource version
			secret.ResourceVersion = foundSecret.ResourceVersion
			err = rm.kubeClient.Update(context.TODO(), secret)
			if err != nil {
				logger.Error(fmt.Sprintf("Failed to update secret %v", secret.Name), zap.Error(err))
				return err
			}
		}
	}
	return nil
}

func (rm *ResourceManager) CreateEndpointSliceIfNotExists(endpointSlice *discoveryv1.EndpointSlice) error {
	foundEndpointSlice := &discoveryv1.EndpointSlice{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: endpointSlice.Name, Namespace: endpointSlice.Namespace,
	}, foundEndpointSlice)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s k8s EndpointSlice", endpointSlice.Name))
		endpointSlice.OwnerReferences = rm.GetOwnerReferences()
		err = rm.kubeClient.Create(context.TODO(), endpointSlice)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create EndpointSlice %s", endpointSlice.Name), zap.Error(err))
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}

func (rm *ResourceManager) DeletePodsByLabel(selectors map[string]string) (err error) {
	podList := &corev1.PodList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
		client.MatchingLabels(selectors),
	}
	if err := rm.kubeClient.List(context.Background(), podList, listOpts...); err != nil {
		return err
	}

	for _, pod := range podList.Items {
		if err := rm.kubeClient.Delete(context.Background(), &pod); err != nil {
			logger.Error("There is a error during pod drop", zap.Error(err))
			//return err
		}
	}

	return nil
}

func (rm *ResourceManager) DeletePod(pod *corev1.Pod) error {
	foundPod := &corev1.Pod{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: pod.Name, Namespace: pod.Namespace,
	}, foundPod)
	if err != nil && !errors.IsNotFound(err) {
		logger.Error(fmt.Sprintf("ERROR DELETE POD %v ", foundPod.Name), zap.Error(err))
		return err
	}
	if err := rm.kubeClient.Delete(context.TODO(), foundPod); err != nil {
		logger.Error(fmt.Sprintf("ERROR DELETE POD %v", foundPod.Name), zap.Error(err))
		return err
	}

	return nil
}

func (rm *ResourceManager) DeletePodWithWaiting(pod *corev1.Pod) error {
	err := rm.DeletePod(pod)
	if err != nil {
		return err
	}
	err = util.WaitDeletePod(pod)
	if err != nil {
		return err
	}
	return nil
}

func (rm *ResourceManager) DeleteDeployment(deploymentName string) error {
	foundDeployment := &appsv1.Deployment{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: deploymentName, Namespace: util.GetNameSpace(),
	}, foundDeployment)
	if err != nil && !errors.IsNotFound(err) {
		logger.Error(fmt.Sprintf("error during Deployment deletion %v ", foundDeployment.Name), zap.Error(err))
		return err
	} else if err != nil {
		logger.Info(fmt.Sprintf("Deployment %s is not exist", deploymentName))
		return nil
	}
	if err := rm.kubeClient.Delete(context.TODO(), foundDeployment); err != nil {
		logger.Error(fmt.Sprintf("error during Deployment deletion %v", foundDeployment.Name), zap.Error(err))
		return err
	}
	err = rm.WaitTillDeploymentDeleted(foundDeployment)
	if err != nil {
		return err
	}
	return nil
}

func (rm *ResourceManager) GetOwnerReferences() []metav1.OwnerReference {
	controller := true
	block := true
	return []metav1.OwnerReference{
		{
			APIVersion:         qubershipv1.GroupVersion.String(),
			Kind:               rm.kind,
			Name:               rm.name,
			UID:                rm.uid,
			Controller:         &controller,
			BlockOwnerDeletion: &block,
		},
	}
}

func (rm *ResourceManager) UpdatePGService() error {
	var svcNames = []string{"postgres-operator", "dbaas-postgres-adapter"}
	for _, svcName := range svcNames {
		svc := rm.GetService(svcName, util.GetNameSpace())
		if svc == nil {
			logger.Info(fmt.Sprintf("Service %s not found, skipping update", svcName))
			continue
		}
		svc.OwnerReferences = rm.GetOwnerReferences()
		// Helm owns the labels of chart-deployed services. Taking them over makes a
		// later server-side apply, the Helm 4 default, fail with a field conflict.
		if !slices.Contains(chartDeployedServices, svcName) {
			svc.Labels = rm.getLabels(svc.ObjectMeta)
		}
		if err := rm.UpdateService(svc); err != nil {
			logger.Error("error during update of pgService in resource_management.go", zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) UpdatePatroniConfigMaps(clusterName string) error {
	var configMaps = []string{fmt.Sprintf("%s-leader", clusterName), fmt.Sprintf("%s-config", clusterName)}
	for _, configMap := range configMaps {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cmap, err := rm.GetConfigMap(configMap)
			if err != nil {
				return err
			}
			cmap.OwnerReferences = rm.GetOwnerReferences()
			_, err = rm.CreateOrUpdateManagedConfigMap(cmap)
			return err
		})
		if err != nil {
			logger.Error("error during update of patroni configMap in resource_management.go", zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) DeleteInitContainer(statefulSetsList []*appsv1.StatefulSet, containerName string) error {

	logger.Info(fmt.Sprintf("Trying to delete init container with name %s", containerName))

	for _, stSet := range statefulSetsList {
		if len(stSet.Spec.Template.Spec.InitContainers) == 0 {
			logger.Info(fmt.Sprintf("skipping delete of initContainers for deployment: %s", stSet.Name))
			continue
		}
		for idx, container := range stSet.Spec.Template.Spec.InitContainers {
			if containerName == container.Name {
				containers := append(stSet.Spec.Template.Spec.InitContainers[:idx], stSet.Spec.Template.Spec.InitContainers[idx+1:]...)
				stSet.Spec.Template.Spec.InitContainers = containers
				break
			}
		}
		if err := rm.CreateOrUpdateStatefulset(stSet, true); err != nil {
			logger.Error(fmt.Sprintf("Can't update Patroni deployment to delete init container %s", containerName), zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) WaitTillDeploymentDeleted(deployment *appsv1.Deployment) error {
	return wait.PollUntilContextTimeout(context.Background(), 10*time.Second, 10*time.Minute, true, func(ctx context.Context) (done bool, err error) {
		found := &appsv1.Deployment{}
		err = rm.kubeClient.Get(context.TODO(), types.NamespacedName{
			Name: deployment.Name, Namespace: deployment.Namespace,
		}, found)

		if errors.IsNotFound(err) {
			return true, nil
		} else if err != nil {
			logger.Error(fmt.Sprintf("deployment %s still exists, retrying", deployment.Name), zap.Error(err))
			return false, nil
		}
		return false, nil
	})
}

func (rm *ResourceManager) CreateServiceIfNotExists(service *corev1.Service) error {
	foundService := &corev1.Service{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: service.Name, Namespace: service.Namespace,
	}, foundService)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s k8s service", service.Name))
		service.Labels = rm.getLabels(service.ObjectMeta)
		err = rm.kubeClient.Create(context.TODO(), service)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create service %s", service.Name), zap.Error(err))
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}
func (rm *ResourceManager) CreateConfigMapIfNotExists(cm *corev1.ConfigMap) error {
	foundCm := &corev1.ConfigMap{}
	logger.Info(fmt.Sprintf("Start to check if %s cm exists", cm.Name))
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: cm.Name, Namespace: cm.Namespace,
	}, foundCm)
	if err != nil && errors.IsNotFound(err) {
		logger.Info(fmt.Sprintf("Creating %s configMap", cm.Name))
		cm.Labels = rm.getLabels(cm.ObjectMeta)
		err = rm.kubeClient.Create(context.TODO(), cm)
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to create configMap %s", cm.Name), zap.Error(err))
			return err
		}
	}
	return nil
}

func (rm *ResourceManager) GetSecret(secretName string) (*corev1.Secret, error) {
	foundSecret := &corev1.Secret{}
	err := rm.kubeClient.Get(context.TODO(), types.NamespacedName{
		Name: secretName, Namespace: util.GetNameSpace(),
	}, foundSecret)
	if err != nil {
		logger.Error(fmt.Sprintf("can't find the secret %s", secretName), zap.Error(err))
		return foundSecret, err
	}
	return foundSecret, nil
}

func (rm *ResourceManager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		if !util.IsHttpAuthEnabled() {
			next.ServeHTTP(w, r)
			return
		}

		authHeader := strings.Split(r.Header.Get("Authorization"), "Bearer ")
		smCustomAudience := util.GetEnv("SM_CUSTOM_AUDIENCE", "")

		if len(authHeader) != 2 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		var reviewRes *k8sauth.TokenReview
		expired := false
		currentTime := time.Now()

		authPair, ok := authHeaders[authHeader[1]]
		if ok {
			tokenSessionTimeout := time.Duration(util.GetEnvAsInt("TOKEN_SESSION_TIMEOUT", 5))
			authTime := authPair.time.Add(tokenSessionTimeout * time.Minute)
			expired = currentTime.After(authTime)
		}

		if !ok || expired {

			logger.Info("Session token expired, re-authentication.")

			tokenReview := &k8sauth.TokenReview{
				Spec: k8sauth.TokenReviewSpec{
					Token: authHeader[1],
				},
			}
			if smCustomAudience != "" {
				tokenReview.Spec.Audiences = []string{smCustomAudience}
			}

			tokenRes, err := rm.kubeClientSet.AuthenticationV1().TokenReviews().
				Create(context.TODO(), tokenReview, metav1.CreateOptions{})

			if err != nil {
				logger.Error("There is an error during TokenReview Request", zap.Error(err))
				w.WriteHeader(http.StatusInternalServerError)
			}
			authHeaders[authHeader[1]] = AuthPair{currentTime, tokenRes}
			reviewRes = tokenRes
		} else {
			reviewRes = authPair.review
		}

		if authenticated(reviewRes) {
			next.ServeHTTP(w, r)
			return
		} else {
			logger.Error(fmt.Sprintf("User %s is unauthorized. Check site-manager configuration", util.GetSmAuthUserName()))
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
}

func (rm *ResourceManager) UpdatePatroniReplicas(replicas int32, clusterName string) error {
	logger.Info(fmt.Sprintf("Trying to scale patroni cluster to %d", replicas))
	var stSetsToUpdate []*appsv1.StatefulSet
	stSetName := fmt.Sprintf("pg-%s-node", clusterName)
	stSetList := &appsv1.StatefulSetList{}
	listOpts := []client.ListOption{
		client.InNamespace(namespace),
	}
	if err := rm.kubeClient.List(context.Background(), stSetList, listOpts...); err == nil {
		for idx := 0; idx < len(stSetList.Items); idx++ {
			stSet := &stSetList.Items[idx]
			if r, e := regexp.MatchString(stSetName, stSet.Name); e == nil && r {
				logger.Info(fmt.Sprintf("Scale %v to %v", stSet.Name, replicas))
				stSet.Spec.Replicas = &replicas
				stSetsToUpdate = append(stSetsToUpdate, stSet)
			}
		}
	} else {
		logger.Error("patroni statefulsets cannot be listed", zap.Error(err))
		return err
	}

	for idx := 0; idx < len(stSetsToUpdate); idx++ {
		err := rm.kubeClient.Update(context.TODO(), stSetsToUpdate[idx])
		if err != nil {
			logger.Error(fmt.Sprintf("Failed to update statefulsets %v to scale to %v", stSetsToUpdate[idx].Name, replicas), zap.Error(err))
			return err
		}
	}
	logger.Info(fmt.Sprintf("%s cluster statefulsets have scaled to %v successfully", clusterName, replicas))
	return nil
}

func (ph *PatroniHelper) IsHealthyWithTimeout(timeout time.Duration, patroniUrl string, pgHost string) (bool, error) {
	if err := wait.PollUntilContextTimeout(context.Background(), time.Second, timeout, true, func(ctx context.Context) (done bool, err error) {
		if ph.IsHealthy(patroniUrl, pgHost) {
			return true, nil
		}
		logger.Info("Patroni cluster is not healthy. Retry...")
		return false, nil
	}); err != nil {
		logger.Info("Patroni cluster is not healthy. No retries left")
		return false, err
	}
	logger.Info("Patroni cluster is healthy.")
	return true, nil
}

func (ph *PatroniHelper) IsHealthyWithTimeoutDuringUpdate(timeout time.Duration, patroniUrl string, pgHost string, replicas int) (bool, error) {
	if err := wait.PollUntilContextTimeout(context.Background(), time.Second, timeout, true, func(ctx context.Context) (done bool, err error) {
		if ph.IsHealthyDuringUpdate(patroniUrl, pgHost, replicas) {
			return true, nil
		}
		logger.Info("Patroni cluster is not healthy. Retry...")
		return false, nil
	}); err != nil {
		logger.Info("Patroni cluster is not healthy. No retries left")
		return false, err
	}
	logger.Info("Patroni cluster is healthy.")
	return true, nil
}

func (rm *ResourceManager) GetPatroniClusterConfig(patroniUrl string) (*ClusterStatus, error) {
	httpC := http.Client{
		Timeout: 5 * time.Second,
	}
	resp, err := httpC.Get(patroniUrl + "cluster")
	if err != nil {
		logger.Error("Get request to patroni cluster failed, retrying")
		return &ClusterStatus{}, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode == http.StatusOK {
		var status ClusterStatus
		d := json.NewDecoder(resp.Body)
		err := d.Decode(&status)
		if err == nil {
			return &status, nil
		} else {
			logger.Error("Failure while config reading", zap.Error(err))
			return &ClusterStatus{}, err
		}
	}
	return &ClusterStatus{}, nil
}

func (rm *ResourceManager) GetChartVersion() string {
	operatorLabels, err := rm.getOperatorLabels()
	if err != nil {
		return ""
	}
	version, found := operatorLabels["app.kubernetes.io/version"]
	if !found {
		return ""
	}
	return version
}

func (rm *ResourceManager) GetDeploymentSessionId() string {
	operatorLabels, err := rm.getOperatorLabels()
	if err != nil {
		return ""
	}
	sessionId, found := operatorLabels["deployment.netcracker.com/sessionId"]
	if !found {
		return ""
	}
	return sessionId
}

func (rm *ResourceManager) getOperatorLabels() (map[string]string, error) {
	deploymentName := strings.ToLower(os.Getenv("OPERATOR_NAME"))

	if deploymentName == "patroni-services" {
		deploymentName = "postgres-operator"
	}

	foundDeployment, err := rm.GetDeploymentsByNameRegExp(deploymentName)
	if err != nil {
		return nil, err
	}
	if len(foundDeployment) == 0 {
		return nil, nil
	}

	deployment := foundDeployment[0]
	labels := deployment.Spec.Template.Labels
	return labels, nil
}

func (rm *ResourceManager) getLabelsForDeployment(deployment *appsv1.Deployment) map[string]string {
	if isDeployedByChart(deployment) {
		return deployment.Labels
	}

	return rm.getLabels(deployment.ObjectMeta)
}

func isDeployedByChart(deployment *appsv1.Deployment) bool {
	return slices.Contains(chartDeployedServices, deployment.Name)
}

func (rm *ResourceManager) getLabels(meta metav1.ObjectMeta) map[string]string {
	mergedLabels := make(map[string]string, len(meta.Labels))
	maps.Copy(mergedLabels, meta.Labels)

	commonLabels := rm.commonLabels(meta.Name)

	for k, v := range commonLabels {
		mergedLabels[k] = v
	}

	return mergedLabels
}

func getCustomAnnotationKeys(annotations map[string]string) []string {
	var keys []string
	for key := range annotations {
		if key != customAnnotationsKey {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func preparePvcCustomAnnotations(pvc *corev1.PersistentVolumeClaim) {
	customAnnotationKeys := getCustomAnnotationKeys(pvc.Annotations)
	if len(customAnnotationKeys) == 0 {
		return
	}
	if pvc.Annotations == nil {
		pvc.Annotations = make(map[string]string)
	}
	pvc.Annotations[customAnnotationsKey] = strings.Join(customAnnotationKeys, ",")
}

func reconcilePvcCustomAnnotations(foundPvc, desiredPvc *corev1.PersistentVolumeClaim) bool {
	changed := false
	customAnnotationKeys := getCustomAnnotationKeys(desiredPvc.Annotations)
	var previousCustomAnnotations []string
	if foundPvc.Annotations != nil {
		if value, exists := foundPvc.Annotations[customAnnotationsKey]; exists {
			for _, key := range strings.Split(value, ",") {
				key = strings.TrimSpace(key)
				if key != "" {
					previousCustomAnnotations = append(previousCustomAnnotations, key)
				}
			}
		}
	}
	// Remove custom annotations which are no longer desired
	for _, key := range previousCustomAnnotations {
		if _, exists := desiredPvc.Annotations[key]; !exists {
			delete(foundPvc.Annotations, key)
			changed = true
		}
	}
	// Add/update desired annotations.
	if len(desiredPvc.Annotations) > 0 && foundPvc.Annotations == nil {
		foundPvc.Annotations = make(map[string]string)
	}

	for key, value := range desiredPvc.Annotations {
		if key == customAnnotationsKey {
			continue
		}

		if foundPvc.Annotations[key] != value {
			foundPvc.Annotations[key] = value
			changed = true
		}
	}

	// Update tracking annotation.
	if len(customAnnotationKeys) > 0 {
		value := strings.Join(customAnnotationKeys, ",")

		if foundPvc.Annotations[customAnnotationsKey] != value {
			foundPvc.Annotations[customAnnotationsKey] = value
			changed = true
		}
	} else {
		if _, exists := foundPvc.Annotations[customAnnotationsKey]; exists {
			delete(foundPvc.Annotations, customAnnotationsKey)
			changed = true
		}
	}

	if len(foundPvc.Annotations) == 0 {
		foundPvc.Annotations = nil
	}

	return changed
}

func (rm *ResourceManager) commonLabels(name string) map[string]string {
	chartVersion := rm.GetChartVersion()
	sessionId := rm.GetDeploymentSessionId()

	operatorName := strings.ToLower(os.Getenv("OPERATOR_NAME"))

	component := "postgres"
	if operatorName == "patroni-services" {
		component = "postgres-services"
		operatorName = "postgres-operator"
	}

	labels := map[string]string{
		"name":                       name,
		"app.kubernetes.io/instance": name,
		"app.kubernetes.io/name":     name,

		"app.kubernetes.io/component":           "backend",
		"app.kubernetes.io/part-of":             component,
		"app.kubernetes.io/managed-by":          "operator",
		"app.kubernetes.io/managed-by-operator": operatorName,
		"app.kubernetes.io/technology":          "go",
	}
	if chartVersion != "" {
		labels["app.kubernetes.io/version"] = chartVersion
	}
	if sessionId != "" {
		labels["deployment.netcracker.com/sessionId"] = sessionId
	}

	if slices.Contains(pythonServices, name) {
		labels["app.kubernetes.io/technology"] = "python"
	}

	return labels
}

func (rm *ResourceManager) WaitForPvcResizeState(pvcName string, namespace string, desiredSize resource.Quantity) (bool, error) {
	restartRequired := false

	err := wait.PollUntilContextTimeout(context.Background(), time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			currentPvc := &corev1.PersistentVolumeClaim{}

			if err := rm.kubeClient.Get(
				ctx,
				types.NamespacedName{
					Name:      pvcName,
					Namespace: namespace,
				},
				currentPvc,
			); err != nil {
				return false, err
			}

			capacity := currentPvc.Status.Capacity[corev1.ResourceStorage]

			if capacity.Cmp(desiredSize) >= 0 {
				return true, nil
			}

			for _, condition := range currentPvc.Status.Conditions {
				if condition.Type == corev1.PersistentVolumeClaimResizing ||
					condition.Type == corev1.PersistentVolumeClaimFileSystemResizePending {

					restartRequired = true
					return true, nil
				}
			}

			return false, nil
		},
	)

	return restartRequired, err
}

func (rm *ResourceManager) WaitForPvcCapacity(pvcName string, namespace string, desiredSize resource.Quantity, timeout time.Duration) (bool, error) {
	resized := false

	err := wait.PollUntilContextTimeout(context.Background(), time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			pvc := &corev1.PersistentVolumeClaim{}

			if err := rm.kubeClient.Get(
				ctx,
				types.NamespacedName{
					Name:      pvcName,
					Namespace: namespace,
				},
				pvc,
			); err != nil {
				logger.Warn(
					fmt.Sprintf("Failed to get PVC %s while waiting for resize, retrying", pvcName),
					zap.Error(err),
				)

				return false, nil
			}

			capacity := pvc.Status.Capacity[corev1.ResourceStorage]

			if capacity.Cmp(desiredSize) >= 0 {
				logger.Info(fmt.Sprintf("PVC %s resize completed: capacity=%s", pvcName, capacity.String()))

				resized = true
				return true, nil
			}

			logger.Info(fmt.Sprintf("Waiting for PVC %s capacity: current=%s desired=%s", pvcName, capacity.String(), desiredSize.String()))

			return false, nil
		},
	)

	if err == context.DeadlineExceeded {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return resized, nil
}

func (rm *ResourceManager) ScaleStatefulSet(name string, replicas int32) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sts := &appsv1.StatefulSet{}

		if err := rm.kubeClient.Get(
			context.TODO(),
			types.NamespacedName{
				Name:      name,
				Namespace: namespace,
			},
			sts,
		); err != nil {
			return err
		}

		sts.Spec.Replicas = &replicas

		return rm.kubeClient.Update(context.TODO(), sts)
	})
}

func (rm *ResourceManager) ScaleDeployment(name string, replicas int32) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		deployment := &appsv1.Deployment{}

		if err := rm.kubeClient.Get(
			context.TODO(),
			types.NamespacedName{
				Name:      name,
				Namespace: namespace,
			},
			deployment,
		); err != nil {
			return err
		}

		deployment.Spec.Replicas = &replicas

		return rm.kubeClient.Update(context.TODO(), deployment)
	})
}
