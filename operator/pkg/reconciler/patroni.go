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

package reconciler

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	goErrors "errors"

	v1 "github.com/Netcracker/pgskipper-operator/api/patroni/v1"
	pgClient "github.com/Netcracker/pgskipper-operator/pkg/client"
	"github.com/Netcracker/pgskipper-operator/pkg/credentials"
	"github.com/Netcracker/pgskipper-operator/pkg/deployment"
	"github.com/Netcracker/pgskipper-operator/pkg/helper"
	"github.com/Netcracker/pgskipper-operator/pkg/patroni"
	"github.com/Netcracker/pgskipper-operator/pkg/powa"
	"github.com/Netcracker/pgskipper-operator/pkg/queryexporter"
	"github.com/Netcracker/pgskipper-operator/pkg/storage"
	"github.com/Netcracker/pgskipper-operator/pkg/upgrade"
	opUtil "github.com/Netcracker/pgskipper-operator/pkg/util"
	"github.com/Netcracker/qubership-credential-manager/pkg/manager"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
)

const drPermanentSlotAnnotation = "netcracker.com/dr-permanent-slot"

var wg sync.WaitGroup

var commands = []string{
	"pg_ctl stop -D /var/lib/pgsql/data/postgresql_node%[1]s",
	"cp -R /var/lib/pgsql/data/postgresql_node%[1]s/pg_wal/* /var/lib/pgsql/pg_wal/",
	"rm -rf /var/lib/pgsql/data/postgresql_node%[1]s/pg_wal_backup",
	"mv /var/lib/pgsql/data/postgresql_node%[1]s/pg_wal /var/lib/pgsql/data/postgresql_node%[1]s/pg_wal_backup",
	"ln -s /var/lib/pgsql/pg_wal /var/lib/pgsql/data/postgresql_node%[1]s",
	"pg_ctl start -D /var/lib/pgsql/data/postgresql_node%[1]s -l /proc/1/fd/1",
	"rm -rf /var/lib/pgsql/data/postgresql_node%[1]s/pg_wal_backup",
}

type PatroniReconciler struct {
	cr      *v1.PatroniCore
	helper  *helper.PatroniHelper
	upgrade *upgrade.Upgrade
	scheme  *runtime.Scheme
	cluster *v1.PatroniClusterSettings
}

func NewPatroniReconciler(cr *v1.PatroniCore, helper *helper.PatroniHelper, upgrade *upgrade.Upgrade, scheme *runtime.Scheme, cluster *v1.PatroniClusterSettings) *PatroniReconciler {
	return &PatroniReconciler{
		cr:      cr,
		helper:  helper,
		upgrade: upgrade,
		scheme:  scheme,
		cluster: cluster,
	}
}

func (r *PatroniReconciler) Reconcile() error {
	cr := r.cr
	patroniSpec := cr.Spec.Patroni
	patroniConfigMap := deployment.ConfigMapForPatroni(r.cluster.ClusterName, r.cluster.PatroniCM, r.cluster.ConfigMapKey)

	if err := r.helper.ReloadPatroniIfLegacyLeader(r.cluster.ClusterName, patroniConfigMap.Name, r.cluster.ConfigMapKey); err != nil {
		logger.Error("Patroni restart for primary label migration failed", zap.Error(err))
		return err
	}

	isStandbyClusterPresent := patroni.IsStandbyClusterConfigurationExist(cr)
	isPgbackrestUsed := cr.Spec.PgBackRest != nil

	masterPod, err := r.helper.GetPodsByLabel(r.cluster.PatroniMasterSelectors)
	if err != nil && !errors.IsNotFound(err) {
		return err
	}

	if len(masterPod.Items) != 0 {
		// save locale version to config map
		r.helper.EnsureLocaleVersion(masterPod.Items[0].Name)
	}

	if cr.Upgrade != nil && cr.Upgrade.Enabled {
		if len(masterPod.Items) == 0 {
			logger.Info("Skipping upgrade procedure: master pod is not available")
			return fmt.Errorf("master pod is not available, cannot perform major upgrade")
		} else if !r.upgrade.CheckUpgrade(cr, r.cluster) {
			logger.Info("Major upgrade is enabled but PostgreSQL version is not changed, skipping upgrade procedure")
			if err := r.upgrade.UpdateUpgradeToDone(); err != nil {
				logger.Error("Cannot reset upgrade flag", zap.Error(err))
				return err
			}
		} else {
			logger.Info("Starting an upgrade procedure")
			time.Sleep(30 * time.Second)
			if err := r.upgrade.ProceedUpgrade(cr, r.cluster); err != nil {
				logger.Error("Cannot upgrade patroni", zap.Error(err))
				return err
			}
		}
	}

	if isStandbyClusterPresent {
		if err := patroni.AddStandbyClusterSettings(cr, patroniConfigMap, r.cluster.ConfigMapKey); err != nil {
			return err
		}
	} else {
		if err := patroni.DeleteStandbyClusterSettings(patroniConfigMap, r.cluster.ConfigMapKey); err != nil {
			return err
		}
	}
	if (patroniSpec.Dcs.Type == "etcd") || (patroniSpec.Dcs.Type == "etcd3") {
		patroni.AddEtcdSettings(cr, patroniConfigMap, r.cluster.ConfigMapKey)
		patroni.UpdatePatroniConfigMap(patroniConfigMap, patroniSpec.Scope, "scope", r.cluster.ConfigMapKey)

	}

	if patroniSpec.Tags != nil {
		patroni.AddTagsSettings(cr, patroniConfigMap, r.cluster.ConfigMapKey)
	}

	if isPgbackrestUsed {
		err := r.preparePgbackRest(cr, patroniConfigMap)
		if err != nil {
			return err
		}
	}

	if _, err := r.helper.CreateOrUpdateConfigMap(patroniConfigMap); err != nil {
		logger.Error(fmt.Sprintf("Cannot create or update config map %s", patroniConfigMap.Name), zap.Error(err))
		return err
	}

	pgParamsConfigMap := deployment.ConfigMapForPostgreSQL(r.cluster.ClusterName, r.cluster.PatroniPropertiesCM)
	if _, err := r.helper.CreateOrUpdateConfigMap(pgParamsConfigMap); err != nil {
		logger.Error(fmt.Sprintf("Cannot create config map %s", pgParamsConfigMap.Name), zap.Error(err))
		return err
	}

	for _, userName := range Secrets {
		logger.Info(fmt.Sprintf("Checking for %s secret existence", userName))
		pgSecret := deployment.PatroniSecret(cr.Namespace, userName, r.cluster.PatroniLabels)
		if err := r.helper.CreateSecretIfNotExists(pgSecret); err != nil {
			logger.Error(fmt.Sprintf("Cannot create secret %s", pgSecret.Name), zap.Error(err))
			return err
		}

	}
	// find possible deployments by pods
	// try to get master pod
	masterPod, err = r.helper.GetPodsByLabel(r.cluster.PatroniMasterSelectors)
	if err != nil {
		if !errors.IsNotFound(err) {
			return err
		}
		logger.Info("Can not get master pod")
	}

	if len(masterPod.Items) != 0 {
		// Ensure services
		err := r.processPatroniServices(cr, patroniSpec)
		if err != nil {
			return err
		}
		// Runs before the health checks below, which stop the reconcile on a degraded cluster.
		if err := r.reconcileDrPermanentSlot(cr); err != nil {
			return err
		}

		isUpgrade := r.upgrade.CheckUpgrade(cr, r.cluster)
		if isUpgrade {
			logger.Info("Proceed Major Upgrade")
			cr.Upgrade.Enabled = true
			return r.Reconcile()
		}
		// check if cluster healthy
		var statefulCount int
		logger.Info("Update Postgres Service")
		patroniStatefulSetName := fmt.Sprintf("pg-%s-node", r.cluster.ClusterName)
		statefulCount, _ = r.helper.GetStatefulsetCountByNameRegExp(patroniStatefulSetName)

		if statefulCount == 0 {
			patroniDeploymentName := fmt.Sprintf("pg-%s-node", r.cluster.ClusterName)
			foundDeployment, err := r.helper.GetDeploymentsByNameRegExp(patroniDeploymentName)
			if err != nil {
				return err
			}
			statefulCount = len(foundDeployment)
			logger.Info(fmt.Sprintf("Statefulset count after deployment check: %v", statefulCount))

		} else {

			if statefulCount, err = r.helper.GetStatefulsetCountByNameRegExp(patroniStatefulSetName); err != nil {
				logger.Error("Can't get existing Patroni Deployments", zap.Error(err))
				return err
			}
			logger.Info(fmt.Sprintf("Statefulset count in update: %v", statefulCount))
		}

		sslVal := deployment.ExtractParamsFromCRByName(cr, "ssl")
		logger.Info(fmt.Sprintf("SSL value obtained from postgreSQLParams: %s", sslVal))
		if sslVal == "off" {
			_ = patroni.SetSslStatus(cr, r.cluster.PatroniUrl)
		}

		if _, err := r.helper.IsHealthyWithTimeoutDuringUpdate(3*time.Minute, r.cluster.PatroniUrl, r.cluster.PgHost, statefulCount); err == nil {
			if !isStandbyClusterPresent {
				logger.Info("Sync replicator password before Patroni pod rollout")
				if err := r.helper.SyncReplicatorPassword(r.cluster.PgHost); err != nil {
					return err
				}
			}

			// check locale version, because different versions can affect postgres data
			localeVersion := r.helper.EnsureLocaleVersion(masterPod.Items[0].Name)

			replicaPods, err := r.helper.GetPodsByLabel(r.cluster.PatroniReplicasSelector)
			if err != nil {
				logger.Error("Can not get replica pods")
				return err
			}
			for _, replica := range replicaPods.Items {
				statefulsetName := replica.Spec.Containers[0].Name
				statefulsetIdx, _ := strconv.Atoi(statefulsetName[len(statefulsetName)-1:])
				logger.Info(fmt.Sprintf("Update replica deployment: %s", statefulsetName))
				if err = r.processPatroniStatefulset(cr, statefulsetIdx); err != nil {
					return err
				}
			}
			// check cluster status with timeout
			logger.Debug("Update replica deployment is successful")
			if _, err := r.helper.IsHealthyWithTimeoutDuringUpdate(3*time.Minute, r.cluster.PatroniUrl, r.cluster.PgHost, statefulCount); err != nil {
				logger.Error("Patroni cluster is not healthy after replicas update")
				return err
			}
			// update master deployment
			statefulsetName := masterPod.Items[0].Spec.Containers[0].Name
			masterStatefulsetIdx, _ := strconv.Atoi(statefulsetName[len(statefulsetName)-1:])
			logger.Debug(fmt.Sprintf("Update master deployment: %s", statefulsetName))
			if err = r.processPatroniStatefulset(cr, masterStatefulsetIdx); err != nil {
				return err
			}

			if len(replicaPods.Items) == 0 && (cr.Spec.Patroni.Replicas-1 > 0) {
				logger.Info("creating new replica deployment")
				for statefulsetIdx := 2; statefulsetIdx <= cr.Spec.Patroni.Replicas; statefulsetIdx++ {
					if err = r.processPatroniStatefulset(cr, statefulsetIdx); err != nil {
						return err
					}
				}
			}

			existingStatefulsets, err := r.helper.GetStatefulsetByNameRegExp(patroniStatefulSetName)
			if err != nil {
				return err
			}

			if len(existingStatefulsets) < cr.Spec.Patroni.Replicas {
				existingIds, err := r.helper.GetStatefulSetIds(existingStatefulsets)
				if err != nil {
					return err
				}
				for eId := 1; eId <= cr.Spec.Patroni.Replicas; eId++ {
					if opUtil.SliceContains(existingIds, eId) {
						continue
					}
					expectedStatefulsetName := fmt.Sprintf("pg-%s-node%d", r.cluster.ClusterName, eId)
					logger.Info(fmt.Sprintf("StatefulSet %s is missing, creating it now", expectedStatefulsetName))
					if err := r.processPatroniStatefulset(cr, eId); err != nil {
						logger.Error(fmt.Sprintf("Failed to create StatefulSet %s", expectedStatefulsetName), zap.Error(err))
						return err
					}
				}
			}

			if _, err := r.helper.IsHealthyWithTimeout(3*time.Minute, r.cluster.PatroniUrl, r.cluster.PgHost); err != nil {
				logger.Error("Patroni cluster is not healthy after master update")
				return err
			}

			if err := r.performLocaleUpgrade(cr, localeVersion); err != nil {
				return err
			}
		} else {
			logger.Error("Patroni cluster is not healthy. Skip Patroni update")
			return err
		}
	} else {
		logger.Info("Postgres service not installed yet. Process new deployment...")
		replicas := patroniSpec.Replicas
		for statefulsetIdx := 1; statefulsetIdx <= replicas; statefulsetIdx++ {
			if err = r.processPatroniStatefulset(cr, statefulsetIdx); err != nil {
				return err
			}
		}

		// Wait for patroni to be ready in case of standby cluster
		if patroni.IsStandbyClusterConfigurationExist(cr) {
			if err := opUtil.WaitForPatroni(cr, r.cluster.PatroniMasterSelectors, r.cluster.PatroniReplicasSelector); err != nil {
				return err
			}
		}

		err := r.processPatroniServices(cr, patroniSpec)
		if err != nil {
			return err
		}
		if err := r.reconcileDrPermanentSlot(cr); err != nil {
			return err
		}
	}

	if isStandbyClusterPresent {
		if err := patroni.AddStandbyClusterConfigurationConfigMap(cr, r.cluster.PatroniUrl); err != nil {
			return err
		}
	} else {
		if err := patroni.ClearStandbyClusterConfigurationConfigMap(r.cluster.PatroniUrl); err != nil {
			return err
		}
	}
	// add necessary shared_preload_libraries and settings
	if cr.Spec.Patroni.Powa.Install {
		powa.UpdatePgSettings(cr)
		powa.UpdatePreloadLibraries(cr)
	}
	// We decide to update preload libraries for exporter by default. In case of supplementary service separation
	queryexporter.UpdatePreloadLibraries(cr)

	// Validate and apply additional settings for use slots
	r.applyUseSlotsAdditionalSettings(cr)

	if err := patroni.UpdatePatroniParams(patroniSpec, r.cluster.PatroniUrl); err != nil {
		logger.Error("Failed to update Patroni Params, exiting", zap.Error(err))
		return err
	}
	pgVersion := r.getPostgreSQLServerVersion()
	if err := patroni.UpdatePostgreSQLParams(patroniSpec, r.cluster.PatroniUrl, pgVersion); err != nil {
		logger.Error("Failed to update PostgreSQL Params, exiting", zap.Error(err))
		return err
	}

	if cr.Spec.PgBackRest != nil {
		if err := patroni.SetWalArchivingForPgBackRest(cr, r.cluster.PatroniUrl); err != nil {
			logger.Error("Failed to update pgBackRest settings, exiting", zap.Error(err))
			return err
		}
	}

	//ldap integration settings
	if cr.Spec.Ldap != nil && cr.Spec.Ldap.Enabled {
		logger.Info("setting up ldap params")
		if err := r.helper.CreatePgAdminRole(r.cluster.PgHost); err != nil {
			logger.Error("Can not create pgadminrole for ldap", zap.Error(err))
			return err
		}
		_ = patroni.SetLdapConfig(cr, r.cluster.PatroniUrl)
	}

	if err := opUtil.WaitForPatroni(cr, r.cluster.PatroniMasterSelectors, r.cluster.PatroniReplicasSelector); err != nil {
		return err
	}

	if patroniSpec.PgWalStorage != nil && patroniSpec.PgWalStorageAutoManage {

		if err := r.helper.PausePatroni(r.cluster.PatroniUrl); err != nil {
			logger.Error("Can not pause patroni to execute pg_wal copying command")
			return err
		}
		if err := r.processPgWalStorageExternal(); err != nil {
			logger.Error("Can not process pg_wal copying. skipping", zap.Error(err))
			//TODO: do we really need to return err here to fail reconciliation ?
		}
		if err := r.helper.ResumePatroni(r.cluster.PatroniUrl); err != nil {
			logger.Error("Can not resume patroni after pg_wal copying command")
			return err
		}
	}

	if err := opUtil.WaitForPatroni(cr, r.cluster.PatroniMasterSelectors, r.cluster.PatroniReplicasSelector); err != nil {
		return err
	}

	if patroniSpec.Powa.Install && !isStandbyClusterPresent {
		if err := powa.SetUpPOWA(r.cluster.PgHost); err != nil {
			return err
		}
	}

	for _, name := range []string{fmt.Sprintf("%s-config", r.cluster.ClusterName), fmt.Sprintf("%s-leader", r.cluster.ClusterName)} {
		cm, err := r.helper.GetConfigMap(name)
		if err != nil {
			if errors.IsNotFound(err) {
				continue
			}
			logger.Error("Failed to fetch ConfigMap", zap.String("name", cm.Name), zap.Error(err))
			return err
		}
		if cm.Annotations == nil {
			cm.Annotations = make(map[string]string)
		}
		cm.Annotations["argocd.argoproj.io/ignore-resource-updates"] = "true"
		if patroniSpec.ConfigMapAnnotations != nil {
			for k, v := range patroniSpec.ConfigMapAnnotations {
				cm.Annotations[k] = v
			}
		}
		if _, err := r.helper.CreateOrUpdateManagedConfigMap(cm); err != nil {
			logger.Error("failed to annotate Patroni ConfigMap", zap.Error(err))
			return err
		}
	}
	return nil
}

func (r *PatroniReconciler) getPostgreSQLServerVersion() int64 {
	selectors := []map[string]string{
		r.cluster.PatroniMasterSelectors,
		r.cluster.PatroniReplicasSelector,
	}
	for _, selector := range selectors {
		pods, err := r.helper.GetPodsByLabel(selector)
		if err != nil {
			continue
		}
		for _, pod := range pods.Items {
			version := r.helper.GetPGVersionFromPod(pod.Name)
			if majorVersion, err := patroni.ParseMajorVersion(version); err == nil {
				return majorVersion
			}
		}
	}
	return 0
}

func (r *PatroniReconciler) processPatroniServices(cr *v1.PatroniCore, patroniSpec *v1.Patroni) error {
	logger.Info("patroni services reconcile started...")
	if (patroniSpec.Dcs.Type == "etcd") || (patroniSpec.Dcs.Type == "etcd3") {
		logger.Info("Creating headless services")
		if err := r.createServicesForEtcdAsDcs(); err != nil {
			logger.Error("Failed to create headless service", zap.Error(err))
			return err
		}
		logger.Info("Creating endpoints for headless services")
		if patroniSpec.CreateEndpoint {
			if err := r.createEndpointsForEtcdAsDcs(); err != nil {
				logger.Error("Failed to create endpoints", zap.Error(err))
				return err
			}
		}
	} else {
		pgService := reconcileService(r.cluster.PostgresServiceName, r.cluster.PatroniLabels,
			r.cluster.PatroniMasterSelectors, deployment.GetPortsForPatroniService(r.cluster.ClusterName), false)
		if err := r.helper.CreateOrUpdateService(pgService); err != nil {
			logger.Error(fmt.Sprintf("Cannot create service %s", pgService.Name), zap.Error(err))
			return err
		}
		pgReadOnlyService := reconcileService(r.cluster.PostgresServiceName+"-ro", r.cluster.PatroniLabels,
			r.cluster.PatroniReplicasSelector, deployment.GetPortsForPatroniService(r.cluster.ClusterName), false)
		if err := r.helper.CreateServiceIfNotExists(pgReadOnlyService); err != nil {
			logger.Error(fmt.Sprintf("Cannot create service %s", pgReadOnlyService.Name), zap.Error(err))
			return err
		}
		patroniApiService := reconcileService(r.cluster.PostgresServiceName+"-api", r.cluster.PatroniLabels,
			r.cluster.PatroniCommonLabels, deployment.GetPortsForPatroniService(r.cluster.ClusterName), false)
		if err := r.helper.CreateServiceIfNotExists(patroniApiService); err != nil {
			logger.Error(fmt.Sprintf("Cannot create service %s", pgService.Name), zap.Error(err))
			return err
		}
		if cr.Spec.PgBackRest != nil {
			pgBackRestService := deployment.GetPgBackRestService(r.cluster.PatroniMasterSelectors, false)
			if err := r.helper.CreateOrUpdateService(pgBackRestService); err != nil {
				logger.Error(fmt.Sprintf("Cannot create service %s", pgBackRestService.Name), zap.Error(err))
				return err
			}
			if cr.Spec.PgBackRest.BackupFromStandby {
				pgBackRestStandbyService := deployment.GetPgBackRestService(r.cluster.PatroniReplicasSelector, true)
				if err := r.helper.CreateOrUpdateService(pgBackRestStandbyService); err != nil {
					logger.Error(fmt.Sprintf("Cannot create service %s", pgBackRestStandbyService.Name), zap.Error(err))
					return err
				}
			}
			pgBackRestHeadless := deployment.GetBackrestHeadless()
			if err := r.helper.CreateOrUpdateService(pgBackRestHeadless); err != nil {
				logger.Error(fmt.Sprintf("Cannot create service %s", pgBackRestHeadless.Name), zap.Error(err))
				return err
			}
		}
	}
	return nil
}

func (r *PatroniReconciler) processPatroniStatefulset(cr *v1.PatroniCore, deploymentIdx int) error {
	// delete patroni deproyments for further replacing
	deploymentName := fmt.Sprintf("pg-%s-node%v", r.cluster.ClusterName, deploymentIdx)
	err := r.helper.DeleteDeployment(deploymentName)
	if err != nil {
		return err
	}

	patroniSpec := cr.Spec.Patroni

	patroniPvcs := []*corev1.PersistentVolumeClaim{
		storage.NewPvc(fmt.Sprintf("%s-data-%v", opUtil.GetPatroniClusterName(cr.Spec.Patroni.ClusterName), deploymentIdx), patroniSpec.Storage, deploymentIdx),
	}

	if patroniSpec.PgWalStorage != nil {
		patroniPvcs = append(patroniPvcs, storage.NewPvc(fmt.Sprintf("%s-wals-data-%v", opUtil.GetPatroniClusterName(cr.Spec.Patroni.ClusterName), deploymentIdx), patroniSpec.PgWalStorage, deploymentIdx))
	}

	if cr.Spec.PgBackRest != nil && strings.ToLower(cr.Spec.PgBackRest.RepoType) == "rwx" {
		pgBackrestStorage := cr.Spec.PgBackRest.Rwx
		pgBackrestStorage.AccessModes = []string{"ReadWriteMany"}

		pgBackrestPvc := storage.NewPvc("pgbackrest-backups", pgBackrestStorage, 1)
		if err := r.helper.CreatePvcIfNotExists(pgBackrestPvc); err != nil {
			logger.Error(fmt.Sprintf("Cannot create pvc %s", pgBackrestPvc.Name), zap.Error(err))
			return err
		}
	}

	if err := r.processPatroniPvcResize(patroniPvcs, deploymentIdx); err != nil {
		return err
	}

	// check deployments
	patroniSfs := deployment.NewPatroniStatefulset(cr, deploymentIdx, r.cluster.ClusterName, r.cluster.PatroniTemplate, r.cluster.PostgreSQLUserConf, r.cluster.PatroniLabels)

	if cr.Spec.PrivateRegistry.Enabled {
		for _, name := range cr.Spec.PrivateRegistry.Names {
			patroniSfs.Spec.Template.Spec.ImagePullSecrets = append(patroniSfs.Spec.Template.Spec.ImagePullSecrets, corev1.LocalObjectReference{Name: name})
		}
	}

	if cr.Spec.Policies != nil {
		logger.Info("Policies is not empty, setting them to Patroni Statefulset")
		patroniSfs.Spec.Template.Spec.Tolerations = cr.Spec.Policies.Tolerations
	}

	// Add Secret Hash
	err = manager.AddCredHashToPodTemplate(credentials.PatroniSecretNames, &patroniSfs.Spec.Template)
	if err != nil {
		logger.Error(fmt.Sprintf("can't add secret HASH to annotations for %s", patroniSfs.Name), zap.Error(err))
		return err
	}

	if err := r.helper.CreateOrUpdateStatefulset(patroniSfs, true); err != nil {
		logger.Error(fmt.Sprintf("Cannot create or update deployment %s", patroniSfs.Name), zap.Error(err))
		return err
	}
	return nil
}

func (r *PatroniReconciler) processPatroniPvcResize(pvcs []*corev1.PersistentVolumeClaim, deploymentIdx int) error {
	var resizingPvcs []*corev1.PersistentVolumeClaim
	restartRequired := false

	for _, pvc := range pvcs {
		resizeInProgress, err := r.helper.CreateOrResizePvc(pvc)
		if err != nil {
			return err
		}

		if resizeInProgress {
			resizingPvcs = append(resizingPvcs, pvc)
		}
	}

	for _, pvc := range resizingPvcs {
		logger.Info(fmt.Sprintf("Waiting for PVC %s resize state", pvc.Name))

		pvcRestartRequired, err := r.helper.WaitForPvcResizeState(
			pvc.Name,
			pvc.Namespace,
			pvc.Spec.Resources.Requests[corev1.ResourceStorage],
		)
		if err != nil {
			return err
		}

		if pvcRestartRequired {
			restartRequired = true
		}
	}

	if !restartRequired {
		return nil
	}

	statefulSetName := fmt.Sprintf("pg-%s-node%d", r.cluster.ClusterName, deploymentIdx)

	podName := fmt.Sprintf("%s-0", statefulSetName)

	if err := r.switchoverIfMaster(podName); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	attempt := 1

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for Patroni PVC resize")
		default:
		}

		delay := 10 * time.Second * time.Duration(1<<(attempt-1))

		logger.Info(fmt.Sprintf("Restarting StatefulSet %s to complete PVC resize, attempt %d, waiting %s", statefulSetName, attempt, delay))

		if err := r.helper.RestartPatroniPodWithWait(podName, delay); err != nil {
			return err
		}

		allResized := true

		for _, pvc := range resizingPvcs {
			desiredSize := pvc.Spec.Resources.Requests[corev1.ResourceStorage]

			resized, err := r.helper.WaitForPvcCapacity(pvc.Name, pvc.Namespace, desiredSize, 30*time.Second)
			if err != nil {
				return err
			}

			if !resized {
				allResized = false
			}
		}

		if allResized {
			return nil
		}

		attempt++
	}
}

func (r *PatroniReconciler) switchoverIfMaster(podName string) error {
	masterPods, err := r.helper.GetPodsByLabel(r.cluster.PatroniMasterSelectors)
	if err != nil {
		return err
	}

	if len(masterPods.Items) != 1 {
		return fmt.Errorf("expected exactly one Patroni master, found %d", len(masterPods.Items))
	}

	currentMaster := masterPods.Items[0].Name

	// Target node is already replica.
	// Nothing to do.
	if currentMaster != podName {
		return nil
	}

	logger.Info(fmt.Sprintf("Patroni node %s is master, switchover is required before restart", podName))

	replicaPods, err := r.helper.GetPodsByLabel(
		r.cluster.PatroniReplicasSelector,
	)
	if err != nil {
		return err
	}

	if len(replicaPods.Items) == 0 {
		return fmt.Errorf("cannot restart Patroni master %s: no replica available for switchover", podName)
	}

	logger.Info(fmt.Sprintf("Switching Patroni master from %s", currentMaster))

	if err := patroni.Switchover(r.cluster.PatroniUrl, currentMaster); err != nil {
		return err
	}

	var newMaster string

	if err := wait.PollUntilContextTimeout(context.Background(), time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			masters, err := r.helper.GetPodsByLabel(
				r.cluster.PatroniMasterSelectors,
			)
			if err != nil {
				return false, nil
			}

			if len(masters.Items) != 1 {
				return false, nil
			}

			if masters.Items[0].Name == currentMaster {
				return false, nil
			}

			newMaster = masters.Items[0].Name
			return true, nil
		},
	); err != nil {
		return fmt.Errorf("timeout waiting for new Patroni master after switchover from %s: %w", currentMaster, err)
	}

	logger.Info(fmt.Sprintf("Patroni switchover completed, new master is %s", newMaster))

	return nil
}

func (r *PatroniReconciler) createEndpointsForEtcdAsDcs() error {
	pgEndpointSlice := reconcileEndpointSlice(r.cluster.PostgresServiceName, r.cluster.PatroniLabels)
	if err := r.helper.CreateEndpointSliceIfNotExists(pgEndpointSlice); err != nil {
		logger.Error(fmt.Sprintf("Cannot create EndpointSlice %s", pgEndpointSlice.Name), zap.Error(err))
		return err
	}

	pgReadOnlyEndpointSlice := reconcileEndpointSlice(r.cluster.PostgresServiceName+"-ro", r.cluster.PatroniLabels)
	if err := r.helper.CreateEndpointSliceIfNotExists(pgReadOnlyEndpointSlice); err != nil {
		logger.Error(fmt.Sprintf("Cannot create EndpointSlice %s", pgReadOnlyEndpointSlice.Name), zap.Error(err))
		return err
	}
	return nil
}

func (r *PatroniReconciler) createServicesForEtcdAsDcs() error {
	pgService := reconcileService(r.cluster.PostgresServiceName, r.cluster.PatroniLabels,
		r.cluster.PatroniMasterSelectors, deployment.GetPortsForPatroniService(r.cluster.ClusterName), true)
	if err := r.helper.CreateOrUpdateService(pgService); err != nil {
		logger.Error(fmt.Sprintf("Cannot create service %s", pgService.Name), zap.Error(err))
		return err
	}
	pgReadOnlyService := reconcileService(r.cluster.PatroniReplicasServiceName+"-ro", r.cluster.PatroniLabels,
		r.cluster.PatroniReplicasSelector, deployment.GetPortsForPatroniService(r.cluster.ClusterName), true)
	if err := r.helper.CreateOrUpdateService(pgReadOnlyService); err != nil {
		logger.Error(fmt.Sprintf("Cannot create service %s", pgReadOnlyService.Name), zap.Error(err))
		return err
	}
	return nil
}

func (r *PatroniReconciler) runLocaleFixScript(pgVersion int64, newLocale string, forced bool) error {
	pgC := pgClient.GetPostgresClient(r.cluster.PgHost)

	err := helper.WaitUntilRecoveryIsDone(pgC)
	if err != nil {
		logger.Error("recovery check failed, during locale update", zap.Error(err))
		return err
	}

	var databaseList []string
	if forced {
		databaseList, err = helper.GetAllDatabases(pgC)
	} else {
		databaseList, err = helper.GetDatabasesForLocaleUpdate(pgC, newLocale)
	}
	if err != nil {
		return err
	}

	logger.Info(fmt.Sprintf("database count for locale fix: %d", len(databaseList)))

	errChan := make(chan error, len(databaseList))
	wg.Wait()
	connCount := 0
	limitPool := 10
	for _, db := range databaseList {
		wg.Add(1)
		connCount++
		go r.fixCollationVersionForDB(pgC, pgVersion, db, errChan)
		if connCount >= limitPool {
			wg.Wait()
			connCount = 0
		}
	}
	wg.Wait()

	close(errChan)
	var errors []error
	for err := range errChan {
		if err != nil {
			errors = append(errors, err)
		}
	}

	if len(errors) > 0 {
		msg := fmt.Sprintf("encountered %d errors during collation version fix", len(errors))
		logger.Error(msg)
		return goErrors.New(msg)
	}
	return nil
}

func (r *PatroniReconciler) fixCollationVersionForDB(pgClient *pgClient.PostgresClient, pgVersion int64, db string, errChan chan<- error) {
	defer wg.Done()

	var err error
	defer func() {
		if err == nil {
			logger.Info(fmt.Sprintf("fix locale for database: %s - OK", db))
		} else {
			logger.Info(fmt.Sprintf("fix locale for database: %s - HAVE PROBLEMS", db))
			errChan <- fmt.Errorf("failed to fix collation version for database %s: %w", db, err)
		}
	}()

	logger.Info(fmt.Sprintf("fix locale for database: %s", db))
	err = pgClient.ExecuteForDB(db, fmt.Sprintf("REINDEX DATABASE CONCURRENTLY \"%s\"", db))
	if err != nil {
		logger.Error(fmt.Sprintf("Cannot reindex database for db: %s", db), zap.Error(err))
		return
	}
	err = pgClient.ExecuteForDB(db, fmt.Sprintf("REINDEX SYSTEM \"%s\"", db))
	if err != nil {
		logger.Error(fmt.Sprintf("Cannot reindex system for db: %s", db), zap.Error(err))
		return
	}
	brokenIndNames, err := findBrokenIndexes(pgClient, db)
	if err != nil {
		logger.Error(fmt.Sprintf("Cannot find broken indexes for db: %s", db), zap.Error(err))
		return
	}

	if len(brokenIndNames) > 0 {
		if err = fixBrokenIndexes(pgClient, db, brokenIndNames); err != nil {
			return
		}
	}

	if pgVersion >= 15 {
		err = pgClient.Execute(fmt.Sprintf("ALTER DATABASE \"%s\" REFRESH COLLATION VERSION", db))
		if err != nil {
			logger.Error(fmt.Sprintf("Cannot alter locale version for db: %s", db), zap.Error(err))
			return
		}
	}

	err = r.refreshDependCollationsVersion(pgClient, db)
	if err != nil {
		logger.Error(fmt.Sprintf("Cannot alter dependent collations version for db: %s", db), zap.Error(err))
	}
}

func fixBrokenIndexes(pgClient *pgClient.PostgresClient, db string, brokenIndNames []string) error {
	logger.Warn(fmt.Sprintf("Broken indexes found for db: %s", db))
	indexesFixed := true
	for _, BrokenIndName := range brokenIndNames {
		dropIndexQuery := fmt.Sprintf("DROP INDEX IF EXISTS %s", BrokenIndName)
		err := pgClient.ExecuteForDB(db, dropIndexQuery)
		if err != nil {
			logger.Error(fmt.Sprintf("Cannot drop index %s for db: %s", BrokenIndName, db), zap.Error(err))
			indexesFixed = false
		}
		if strings.Contains(BrokenIndName, "_ccnew") {
			indexNameOld := fmt.Sprintf("%s\"", strings.Split(BrokenIndName, "_ccnew")[0])
			err = pgClient.ExecuteForDB(db, fmt.Sprintf("REINDEX INDEX CONCURRENTLY %s", indexNameOld))
			if err != nil {
				logger.Error(fmt.Sprintf("Cannot reindex index %s for db: %s", indexNameOld, db), zap.Error(err))
				indexesFixed = false
			}
		}
	}

	if indexesFixed {
		// check if some indexes have not been fixed
		remainingIndexes, err := findBrokenIndexes(pgClient, db)
		if err != nil {
			logger.Error(fmt.Sprintf("Cannot find broken indexes for db: %s", db), zap.Error(err))
			return err
		}

		if len(remainingIndexes) > 0 {
			logger.Error(fmt.Sprintf("Broken indexes %v still present in db: %s", remainingIndexes, db))
			return fmt.Errorf("broken indexes still present in db: %s", db)
		}

		logger.Info(fmt.Sprintf("Broken indexes fixed for db: %s", db))
	} else {
		msg := fmt.Sprintf("Broken indexes not fixed for db: %s", db)
		logger.Error(msg)
		return goErrors.New(msg)
	}
	return nil
}

func findBrokenIndexes(pgClient *pgClient.PostgresClient, db string) ([]string, error) {
	logger.Debug(fmt.Sprintf("check broken indexes for db: %s", db))

	brokenIndexQuery := `
		SELECT
			n.nspname AS schema_name,
			c.relname AS index_name
		FROM
			pg_index i
		JOIN
			pg_class c ON i.indexrelid = c.oid
		JOIN
			pg_namespace n ON c.relnamespace = n.oid
		WHERE
			n.nspname NOT IN ('pg_catalog', 'information_schema') AND i.indisvalid = false AND ( c.relname like '%_ccnew%' or c.relname like '%_ccold%')
		ORDER BY
				schema_name, index_name;`

	conn, err := pgClient.GetConnectionToDb(db)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = conn.Close(context.Background())
	}()

	rows, err := conn.Query(context.Background(), brokenIndexQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	indexNames := make([]string, 0)
	var schemaName string
	var indexName string
	for rows.Next() {
		err = rows.Scan(&schemaName, &indexName)
		if err != nil {
			return nil, err
		}
		indexNames = append(indexNames, fmt.Sprintf("\"%s\".\"%s\"", schemaName, indexName))
	}
	return indexNames, nil
}

func (r *PatroniReconciler) refreshDependCollationsVersion(pgClient *pgClient.PostgresClient, db string) error {
	cForRefresh, err := r.getCollationsForRefresh(pgClient, db)
	if err != nil {
		return err
	}
	for _, collation := range cForRefresh {
		err := pgClient.ExecuteForDB(db, fmt.Sprintf("ALTER COLLATION \"%s\" REFRESH VERSION", collation))
		if err != nil {
			logger.Warn(fmt.Sprintf("Cannot alter collation %s version for db: %s", collation, db), zap.Error(err))
			return err
		}
	}
	return nil
}

// Get all collations with version mismatch for database
func (r *PatroniReconciler) getCollationsForRefresh(pgClient *pgClient.PostgresClient, db string) ([]string, error) {

	cForRefresh := make([]string, 0)
	conn, err := pgClient.GetConnectionToDb(db)
	if err != nil {
		return nil, err
	}
	defer func() {
		err := conn.Close(context.Background())
		if err != nil {
			logger.Error("error during closing connection", zap.Error(err))
		}
	}()

	rows, err := conn.Query(context.Background(), `SELECT distinct c.collname AS "Collation"
			FROM pg_depend d
			JOIN pg_collation c ON (refclassid = 'pg_collation'::regclass AND refobjid = c.oid)
			WHERE c.collversion <> pg_collation_actual_version(c.oid) or c.collversion is null;`)
	if err != nil {
		logger.Error(fmt.Sprintf("error during fetching collations for database %s", db))
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var collation string
		err = rows.Scan(&collation)
		if err != nil {
			logger.Error(fmt.Sprintf("error during scan collation for database %s", db))
			return nil, err
		}
		cForRefresh = append(cForRefresh, collation)
	}

	return cForRefresh, nil
}

func (r *PatroniReconciler) processPgWalStorageExternal() error {

	logger.Info("Start pg_wal copying process")

	replicaPods, err := r.helper.GetPodsByLabel(r.cluster.PatroniReplicasSelector)
	if err != nil {
		logger.Warn("Can not get replica pods to execute pg_wal copying command")
	}

	for _, replica := range replicaPods.Items {
		replicaIdx := replica.Spec.Containers[0].Name[len(replica.Spec.Containers[0].Name)-1:]
		if !r.checkSymlinkAlreadyExist(replica.Name, replicaIdx) {
			if err = r.execWalMovingForNode(replica.Name, replicaIdx); err != nil {
				logger.Error("Can not copy pg_wal files", zap.Error(err))
				return err
			}
		} else {
			logger.Info("pg_wal symlink already exist - skip pg_wal copying process ")
		}
	}

	masterPod, err := r.helper.GetPodsByLabel(r.cluster.PatroniMasterSelectors)
	if err != nil {
		logger.Warn("Can not get master pod to execute pg_wal copying command")
		return err
	}

	masterIdx := masterPod.Items[0].Spec.Containers[0].Name[len(masterPod.Items[0].Spec.Containers[0].Name)-1:]
	if !r.checkSymlinkAlreadyExist(masterPod.Items[0].Name, masterIdx) {
		if err = r.execWalMovingForNode(masterPod.Items[0].Name, masterIdx); err != nil {
			logger.Error("Can not copy pg_wal files", zap.Error(err))
			return err
		}
	} else {
		logger.Info("pg_wal symlink already exist - skip pg_wal copying process ")
	}

	return nil
}

func (r PatroniReconciler) execWalMovingForNode(podName, podIdentity string) error {
	logger.Info(fmt.Sprintf("Exec pg_wal copying process for node: %s", podName))

	for _, cmd := range commands {
		cmd = fmt.Sprintf(cmd, podIdentity)
		_, errMsg, err := r.helper.ExecCmdOnPatroniPod(podName, namespace, cmd)
		if err != nil {
			logger.Error(fmt.Sprintf("Command: %s - failed. errMsg: %s", cmd, errMsg), zap.Error(err))
			return err
		}
	}
	return nil
}

func (r PatroniReconciler) checkSymlinkAlreadyExist(podName, podIdentity string) bool {

	cmd := fmt.Sprintf("if [ -L /var/lib/pgsql/data/postgresql_node%s/pg_wal ]; then echo true ; else echo false; fi", podIdentity)
	result, _, err := r.helper.ExecCmdOnPatroniPod(podName, namespace, cmd)
	if err != nil {
		logger.Error("Check if symlink already exist failed", zap.Error(err))
		return false
	}
	return strings.TrimSpace(result) == "true"
}

func (r *PatroniReconciler) preparePgbackRest(cr *v1.PatroniCore, patroniConfigMap *corev1.ConfigMap) error {
	// Prepare pgbackrest configuration CM
	pgBackRestCm := deployment.GetPgBackRestCM(cr)
	if _, err := r.helper.CreateOrUpdateConfigMap(pgBackRestCm); err != nil {
		logger.Error(fmt.Sprintf("Cannot create or update config map %s", "pgbackrest-config"), zap.Error(err))
		return err
	}

	// Add pgbackrest section to patroni CM
	pgbackrest := map[string]string{
		"command":   patroni.GetCommandForPgbackrest(cr, "pgbackrest --stanza=patroni --type=standby --delta --log-level-file=detail restore"),
		"keep_data": "true",
		"no_params": "true",
	}
	_, err := patroni.UpdatePgbackRestSettings(patroniConfigMap, pgbackrest, r.cluster.ConfigMapKey)
	if err != nil {
		logger.Error("Failed to update pgbackrest settings", zap.Error(err))
		return err
	}

	// Generate SSH keys for patroni ssh connection via pgbackrest
	if cr.Spec.PgBackRest.BackupFromStandby {
		_, err := r.helper.GetSecret(deployment.SSHKeysSecret)
		if err != nil {
			if errors.IsNotFound(err) {
				logger.Info("Generation of RSA keys for pgbackrest started...")
				srvPrivateRSA, srvPublicRSA, _ := opUtil.GenerateSSHKeyPair(4096)
				secretData := map[string][]byte{"id_rsa": []byte(srvPrivateRSA), "id_rsa.pub": []byte(srvPublicRSA)}

				secret := &corev1.Secret{
					Type: corev1.SecretTypeOpaque,
					ObjectMeta: metav1.ObjectMeta{
						Name:      deployment.SSHKeysSecret,
						Namespace: opUtil.GetNameSpace(),
						Labels:    r.cluster.PatroniLabels,
					},
					Data: secretData,
				}
				err := r.helper.CreateSecretIfNotExists(secret)
				if err != nil {
					return err
				}
			} else {
				return err
			}
		}
	}
	return nil
}

func (r *PatroniReconciler) performLocaleUpgrade(cr *v1.PatroniCore, localeVersion string) error {
	// Compare locale versions and run the collation fix. Standby clusters only record the current version.
	updatedMasterPod, err := r.helper.GetPodsByLabel(r.cluster.PatroniMasterSelectors)
	if err != nil || len(updatedMasterPod.Items) == 0 {
		logger.Error("Cannot read master pod for locale version update", zap.Error(err))
		if err != nil {
			return err
		}
		return fmt.Errorf("master pod is not available, cannot update locale version")
	}
	podName := updatedMasterPod.Items[0].Name
	newLocaleVersion := r.helper.GetLocaleVersionFromPod(podName)
	if patroni.IsStandbyClusterConfigurationExist(cr) {
		if newLocaleVersion != localeVersion {
			logger.Info(fmt.Sprintf("Updating locale version in deployment-info from %s to %s", localeVersion, newLocaleVersion))
			r.helper.StoreDataToCM("locale-version", newLocaleVersion)
		}
		return nil
	}

	pgVersion, err := strconv.ParseInt(r.helper.GetPGVersionFromPod(podName), 10, 64)
	if err != nil {
		logger.Error("cannot parse pg version")
		return err
	}
	if localeVersion != newLocaleVersion || cr.Spec.Patroni.ForceCollationVersionUpgrade {
		logger.Warn(fmt.Sprintf("New os locale version is %s, but previous was %s. A collation version mismatch occurred in databases. Run locale fix script", newLocaleVersion, localeVersion))
		err = r.runLocaleFixScript(pgVersion, newLocaleVersion, cr.Spec.Patroni.ForceCollationVersionUpgrade)
		if err != nil {
			return err
		}
		r.helper.StoreDataToCM("locale-version", newLocaleVersion)
	}
	return nil
}

func (r *PatroniReconciler) reconcileDrPermanentSlot(cr *v1.PatroniCore) error {
	managedSlot := cr.Annotations[drPermanentSlotAnnotation]

	if !patroni.IsDrPermanentSlotEnabled(cr) {
		if managedSlot == "" {
			return nil
		}
		return r.removeManagedDrPermanentSlot(cr, managedSlot)
	}

	if !cr.Spec.Patroni.UseSlots {
		return fmt.Errorf("spec.patroni.drPermanentSlot requires spec.patroni.useSlots: " +
			"set useSlots to true so that max_slot_wal_keep_size limits the WAL kept for the DR slot")
	}

	slotName := patroni.GetDrPermanentSlotName(cr)
	if managedSlot != "" && managedSlot != slotName {
		logger.Warn(fmt.Sprintf("The operator manages permanent DR slot %s, but the expected slot is %s. "+
			"Slot %s is no longer managed; remove it from the Patroni config if it is not needed.",
			managedSlot, slotName, managedSlot))
	}
	owned := managedSlot == slotName

	found, slot, err := patroni.GetPermanentSlot(slotName, r.cluster.PatroniUrl)
	if err != nil {
		return err
	}
	if found {
		if err := validateDrPermanentSlot(slotName, slot); err != nil {
			return err
		}
		if !owned {
			logger.Info(fmt.Sprintf(
				"Permanent physical slot %s already exists and is user-managed; leaving it as is", slotName))
		}
		return nil
	}

	if !owned {
		if err := r.helper.PatchPatroniCoreAnnotation(cr, drPermanentSlotAnnotation, &slotName); err != nil {
			return err
		}
	}
	return patroni.AddPermanentPhysicalSlot(slotName, r.cluster.PatroniUrl)
}

func (r *PatroniReconciler) removeManagedDrPermanentSlot(cr *v1.PatroniCore, slotName string) error {
	found, _, err := patroni.GetPermanentSlot(slotName, r.cluster.PatroniUrl)
	if err != nil {
		return err
	}
	if found {
		active, err := r.helper.IsReplicationSlotActive(r.cluster.PgHost, slotName)
		if err != nil {
			return fmt.Errorf("cannot check whether permanent DR slot %s is in use, so it is kept: %w", slotName, err)
		}
		if active {
			return fmt.Errorf("permanent DR slot %s is kept because a standby is streaming through it: "+
				"decommission the standby site, or set spec.patroni.drPermanentSlot back to true", slotName)
		}
		logger.Warn(fmt.Sprintf("Removing permanent DR slot %s. A standby site that uses it as primary_slot_name "+
			"cannot reconnect until the slot is created again.", slotName))
		if err := patroni.RemovePermanentSlot(slotName, r.cluster.PatroniUrl); err != nil {
			return err
		}
	}
	// Remove the record last: if the operator stops before this point, the next reconcile retries the removal.
	return r.helper.PatchPatroniCoreAnnotation(cr, drPermanentSlotAnnotation, nil)
}

func validateDrPermanentSlot(slotName string, slot patroni.PermanentSlot) error {
	if slot.Type != patroni.SlotTypePhysical {
		return fmt.Errorf("permanent slot %s already exists with type %q,"+
			"but the standby site needs a physical slot with this name: "+
			"remove the slot from the Patroni config or rename it, or set spec.patroni.drPermanentSlot to false. "+
			"The operator does not change the type of an existing slot", slotName, slot.Type)
	}
	if slot.ClusterType != "" {
		return fmt.Errorf("permanent physical slot %s is restricted to cluster_type %q,"+
			"but a DR slot has to exist on the active "+
			"and on the standby site, because the two sites swap roles:"+
			"remove cluster_type from the slot in the Patroni config, "+
			"or set spec.patroni.drPermanentSlot to false", slotName, slot.ClusterType)
	}
	return nil
}

func (r *PatroniReconciler) applyUseSlotsAdditionalSettings(cr *v1.PatroniCore) {
	if cr.Spec == nil || cr.Spec.Patroni == nil || !cr.Spec.Patroni.UseSlots {
		return
	}

	ensureMaxSlotWalKeepSize(cr)

	masterPods, err := r.helper.GetPodsByLabel(r.cluster.PatroniMasterSelectors)
	if err != nil || len(masterPods.Items) == 0 {
		logger.Warn("Cannot determine PostgreSQL version for useSlots companion settings; skipping")
		return
	}

	versionStr := r.helper.GetPGVersion(masterPods.Items[0].Name)
	if versionStr == "" {
		logger.Warn("PostgreSQL version is empty; skipping useSlots companion settings")
		return
	}

	pgVersion, err := strconv.ParseInt(versionStr, 10, 64)
	if err != nil {
		logger.Warn(fmt.Sprintf("Cannot parse PostgreSQL version %q; skipping useSlots companion settings", versionStr), zap.Error(err))
		return
	}

	if pgVersion >= 17 {
		logger.Info(fmt.Sprintf("useSlots is enabled on PostgreSQL %d; ensuring hot_standby_feedback=on and sync_replication_slots=on", pgVersion))
		ensurePostgreSQLParam(cr, "hot_standby_feedback", "on")
		ensurePostgreSQLParam(cr, "sync_replication_slots", "on")
		return
	}

	logger.Info(fmt.Sprintf("useSlots is enabled on PostgreSQL %d; ensuring pg_failover_slots and hot_standby_feedback=on", pgVersion))
	helper.UpdatePreloadLibraries(cr, []string{"pg_failover_slots"})
	ensureSharedPreloadLibrary(cr, "pg_failover_slots")
	ensurePostgreSQLParam(cr, "hot_standby_feedback", "on")
}

func ensureMaxSlotWalKeepSize(cr *v1.PatroniCore) {
	if _, ok := getPostgreSQLParam(cr, "max_slot_wal_keep_size"); ok {
		return
	}

	if cr.Spec.Patroni.Storage == nil || cr.Spec.Patroni.Storage.Size == "" {
		logger.Warn("Cannot set max_slot_wal_keep_size: storage size is not configured")
		return
	}

	qty, err := resource.ParseQuantity(cr.Spec.Patroni.Storage.Size)
	if err != nil {
		logger.Warn(fmt.Sprintf("Cannot parse storage size %q for max_slot_wal_keep_size", cr.Spec.Patroni.Storage.Size), zap.Error(err))
		return
	}

	twentyPercent := opUtil.PercentOf(qty, 20)
	twentyPercentBytes := twentyPercent.Value()
	if twentyPercentBytes <= 0 {
		logger.Warn("Computed max_slot_wal_keep_size from storage size is non-positive; skipping")
		return
	}

	pgSize := formatBytesAsPgSize(twentyPercentBytes)
	logger.Info(fmt.Sprintf("Setting max_slot_wal_keep_size to 20%% of storage size (%s) = %s", cr.Spec.Patroni.Storage.Size, pgSize))
	ensurePostgreSQLParam(cr, "max_slot_wal_keep_size", pgSize)
}

func formatBytesAsPgSize(bytes int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case bytes >= gb && bytes%gb == 0:
		return fmt.Sprintf("%dGB", bytes/gb)
	case bytes >= mb:
		return fmt.Sprintf("%dMB", bytes/mb)
	case bytes >= kb:
		return fmt.Sprintf("%dkB", bytes/kb)
	default:
		return fmt.Sprintf("%dB", bytes)
	}
}

func getPostgreSQLParam(cr *v1.PatroniCore, key string) (string, bool) {
	for _, param := range cr.Spec.Patroni.PostgreSQLParams {
		normalized := strings.Replace(param, "=", ":", 1)
		parts := strings.SplitN(normalized, ":", 2)
		if strings.TrimSpace(parts[0]) != key {
			continue
		}
		if len(parts) < 2 {
			return "", true
		}
		return strings.TrimSpace(parts[1]), true
	}
	return "", false
}

func ensureSharedPreloadLibrary(cr *v1.PatroniCore, library string) {
	for _, param := range cr.Spec.Patroni.PostgreSQLParams {
		normalized := strings.Replace(param, "=", ":", 1)
		parts := strings.SplitN(normalized, ":", 2)
		if strings.TrimSpace(parts[0]) == "shared_preload_libraries" {
			return
		}
	}
	logger.Warn("Parameter shared_preload_libraries was not found, adding only library: " + library)
	cr.Spec.Patroni.PostgreSQLParams = append(cr.Spec.Patroni.PostgreSQLParams, "shared_preload_libraries: "+library)
}

func ensurePostgreSQLParam(cr *v1.PatroniCore, key, value string) {
	for i, param := range cr.Spec.Patroni.PostgreSQLParams {
		normalized := strings.Replace(param, "=", ":", 1)
		parts := strings.SplitN(normalized, ":", 2)
		if strings.TrimSpace(parts[0]) != key {
			continue
		}
		cr.Spec.Patroni.PostgreSQLParams[i] = key + ": " + value
		return
	}
	cr.Spec.Patroni.PostgreSQLParams = append(cr.Spec.Patroni.PostgreSQLParams, key+": "+value)
}
