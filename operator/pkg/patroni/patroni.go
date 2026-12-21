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

package patroni

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	qubershipv1 "github.com/Netcracker/pgskipper-operator/api/apps/v1"
	patroniv1 "github.com/Netcracker/pgskipper-operator/api/patroni/v1"
	"github.com/google/go-cmp/cmp"

	yaml "gopkg.in/yaml.v2"
	corev1 "k8s.io/api/core/v1"

	"github.com/Netcracker/pgskipper-operator/pkg/util"
	"github.com/Netcracker/pgskipper-operator/pkg/util/constants"
	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	SlotTypePhysical     = "physical"
	slotTypeUnknown      = "unknown"
	configRequestTimeout = time.Minute
)

var (
	logger               = util.GetLogger()
	outputPluginsDefault = []string{"pgoutput", "test_decoding", "decoderbufs"}
	outputPluginMap      = map[string]string{
		"pglogical": "pglogical_output",
	}
	configRequestClient = &http.Client{Timeout: 15 * time.Second}
)

type ClusterResponse struct {
	Members []Members `json:"members"`
}

type Members map[string]interface{}

type PermanentSlot struct {
	Type        string
	ClusterType string
}

func AddPatroniBasicAuth(req *http.Request) {
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
	default:
		return
	}
	username := util.ReadSecretFile(util.PatroniRestApiCredsPath+"username", "")
	password := util.ReadSecretFile(util.PatroniRestApiCredsPath+"password", "")
	if username != "" && password != "" {
		req.SetBasicAuth(username, password)
	}
}

func patroniPost(client *http.Client, url string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	AddPatroniBasicAuth(req)
	return client.Do(req)
}

func SetWalArchiving(spec qubershipv1.PatroniServicesSpec, patroniUrl string) error {
	postgreSQLParams := map[string]interface{}{}
	recoveryParams := map[string]string{}
	if spec.PgBackRest != nil {
		logger.Info("pgBackRest feature is turned On, skipping wal archiving settings")
		return nil
	} else if spec.BackupDaemon.WalArchiving {
		logger.Info("WAL Archiving is turned On, settings archive_command and restore_command")
		postgreSQLParams["archive_mode"] = constants.ArchiveModeOn
		postgreSQLParams["archive_command"] = constants.ArchiveCommand
		recoveryParams["restore_command"] = constants.RestoreCommand
	} else if !spec.BackupDaemon.RetainArchiveSettings {
		logger.Info("WAL Archiving is turned Off, omitting archive_command and restore_command")
		postgreSQLParams["archive_mode"] = constants.ArchiveModeOff
		postgreSQLParams["archive_command"] = ""
		recoveryParams["restore_command"] = ""
	}

	return setArchivingConfiguration(postgreSQLParams, recoveryParams, patroniUrl)
}

func SetWalArchivingForPgBackRest(cr *patroniv1.PatroniCore, patroniUrl string) error {
	postgreSQLParams := map[string]interface{}{}
	recoveryParams := map[string]string{}
	if cr.Spec.PgBackRest != nil {
		logger.Info("pgBackRest feature is turned On, settings archive_command and restore_command for pgBackRest option")
		postgreSQLParams["archive_mode"] = constants.ArchiveModeOn
		postgreSQLParams["archive_command"] = constants.PgBackRestArchiveCommand

		recoveryParams["restore_command"] = GetCommandForPgbackrest(cr, constants.PgBackRestRestoreCommand)
	}

	return setArchivingConfiguration(postgreSQLParams, recoveryParams, patroniUrl)
}

func setArchivingConfiguration(postgreSQLParams map[string]interface{}, recoveryParams map[string]string, patroniUrl string) error {
	patroniParams := map[string]interface{}{}

	patroniParams["parameters"] = postgreSQLParams
	patroniParams["recovery_conf"] = recoveryParams

	patchData := map[string]interface{}{
		"postgresql": patroniParams,
	}

	// send update to patroni
	if err := UpdatePatroniConfig(patchData, patroniUrl); err != nil {
		logger.Error("Failed to patch postgresql params via patroni", zap.Error(err))
		return err
	}
	return nil
}

func UpdatePgbackRestSettings(configMap *corev1.ConfigMap, settings interface{}, configMapKey string) (*corev1.ConfigMap, error) {
	var config map[string]interface{}

	if err := yaml.Unmarshal([]byte(configMap.Data[configMapKey]), &config); err != nil {
		logger.Error("Could not unmarshal patroni config map", zap.Error(err))
		return configMap, err
	}

	bootstrap, ok := config["bootstrap"].(map[interface{}]interface{})
	if !ok {
		err := fmt.Errorf("invalid bootstrap configuration")
		logger.Error(err.Error())
		return configMap, err
	}

	dcs, ok := bootstrap["dcs"].(map[interface{}]interface{})
	if !ok {
		err := fmt.Errorf("invalid dcs configuration")
		logger.Error(err.Error())
		return configMap, err
	}

	postgresql, ok := dcs["postgresql"].(map[interface{}]interface{})
	if !ok {
		err := fmt.Errorf("invalid postgresql configuration")
		logger.Error(err.Error())
		return configMap, err
	}

	postgresql["pgbackrest"] = settings
	postgresql["create_replica_methods"] = []string{"pgbackrest", "basebackup"}

	result, err := yaml.Marshal(config)
	if err != nil {
		logger.Error("Could not marshal patroni config map", zap.Error(err))
		return configMap, err
	}

	configMap.Data[configMapKey] = string(result)
	return configMap, nil
}

func AddStandbyClusterSettings(cr *patroniv1.PatroniCore, configMap *corev1.ConfigMap, configMapKey string) error {
	logger.Info("Apply standby cluster configuration in patroni template config map")
	standbyClusterConfiguration := getStandbyClusterConfiguration(cr)
	_, err := updateStandbyClusterSettings(configMap, standbyClusterConfiguration, configMapKey)
	return err
}

func DeleteStandbyClusterSettings(configMap *corev1.ConfigMap, configMapKey string) error {
	logger.Info("Delete standby cluster configuration in patroni template config map")
	_, err := updateStandbyClusterSettings(configMap, "", configMapKey)
	return err
}

func ClearStandbyClusterConfigurationConfigMap(patroniUrl string) error {
	logger.Info("Clear standby cluster configuration in patroni config map")
	emptyStandbyClusterParm := map[string]interface{}{
		"standby_cluster": "",
	}
	if err := UpdatePatroniConfig(emptyStandbyClusterParm, patroniUrl); err != nil {
		logger.Error("Failed to update patroni config, exiting", zap.Error(err))
		return err
	}
	return nil
}

func AddStandbyClusterConfigurationConfigMap(cr *patroniv1.PatroniCore, patroniUrl string) error {
	standby := cr.Spec.Patroni.StandbyCluster
	return UpdateStandbyClusterConfiguration(cr, standby.Host, standby.Port, patroniUrl)
}

func UpdateStandbyClusterConfiguration(cr *patroniv1.PatroniCore, host string, port int, patroniUrl string) error {
	settings := GetStandbyClusterConfigurationWithHost(cr, host, port)
	return UpdatePatroniConfig(map[string]interface{}{"standby_cluster": settings}, patroniUrl)
}

func SetSslStatus(cr *patroniv1.PatroniCore, patroniUrl string) error {
	postgreSQLParams := map[string]string{}
	logger.Info("Adding ssl configuration to patroni config")
	if cr.Spec.Tls != nil && !cr.Spec.Tls.Enabled {
		postgreSQLParams["ssl"] = "off"
		patchData := map[string]interface{}{
			"postgresql": map[string]interface{}{
				"parameters": postgreSQLParams,
			},
		}
		if err := UpdatePatroniConfig(patchData, patroniUrl); err != nil {
			logger.Error("Failed to update patroni config with ssl configuration, exiting", zap.Error(err))
			return err
		}
	}
	return nil
}

func GetPatroniCurrentConfig(patroniUrl string) (map[string]interface{}, error) {

	resp, err := http.Get(patroniUrl + "/config")
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve patroni config: %w", err)
	}
	defer func() {
		err := resp.Body.Close()
		if err != nil {
			logger.Error("Error during closing response body", zap.Error(err))
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code %d while retrieving patroni config", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var config map[string]interface{}
	if err := json.Unmarshal(body, &config); err != nil {
		return nil, fmt.Errorf("failed to unmarshal patroni config: %w", err)
	}

	return config, nil
}

func SetLdapConfig(cr *patroniv1.PatroniCore, patroniUrl string) error {
	logger.Info("Adding LDAP configuration to Patroni config")

	// Generate the LDAP configuration string
	ldapConfig := GenerateLDAPConfig(cr)

	// Retrieve existing Patroni configuration
	currentConfig, err := GetPatroniCurrentConfig(patroniUrl)
	if err != nil {
		logger.Error("Failed to retrieve current Patroni configuration", zap.Error(err))
		return err
	}

	// Retrieve the existing pg_hba entries
	currentPgHBA, ok := currentConfig["postgresql"].(map[string]interface{})["pg_hba"].([]interface{})
	if !ok {
		logger.Error("Failed to parse current pg_hba entries")
		return fmt.Errorf("invalid format for pg_hba entries")
	}

	// Convert currentPgHBA to a slice of strings
	var pgHBAEntries []string
	for _, entry := range currentPgHBA {
		if str, ok := entry.(string); ok {
			pgHBAEntries = append(pgHBAEntries, str)
		}
	}

	// Find the index of the first 'md5' entry in pg_hba to insert LDAP rules before it
	var md5Index int
	for i, entry := range pgHBAEntries {
		if strings.Contains(entry, "md5") {
			md5Index = i
			break
		}
	}

	// Insert LDAP config entries right before the first 'md5' entry so as to prevent failure of reconciliation cycle
	pgHBAEntries = append(pgHBAEntries[:md5Index], append(ldapConfig, pgHBAEntries[md5Index:]...)...)

	// Convert back pgHBAEntries to []interface{} to match the format of the original pg_hba
	var updatedPgHBA []interface{}
	for _, entry := range pgHBAEntries {
		updatedPgHBA = append(updatedPgHBA, entry)
	}

	// Update patchData with the modified pg_hba entries
	patchData := map[string]interface{}{
		"postgresql": map[string]interface{}{
			"pg_hba": updatedPgHBA,
		},
	}

	// Updating Patroni configuration
	if err := UpdatePatroniConfig(patchData, patroniUrl); err != nil {
		logger.Error("Failed to update Patroni config with LDAP configuration, exiting", zap.Error(err))
		return err
	}

	return nil
}

func IsStandbyClusterConfigurationExist(cr *patroniv1.PatroniCore) bool {
	standbyCluster := cr.Spec.Patroni.StandbyCluster
	emptyStandbyCluster := &patroniv1.StandbyCluster{}
	// return true if standby cluster is not empty
	return standbyCluster != nil && !cmp.Equal(emptyStandbyCluster, standbyCluster)
}

func IsPatroniHasDisabledStatus(cr *qubershipv1.PatroniServices) bool {
	smStatus := cr.Status.SiteManagerStatus
	return smStatus.Mode == "disabled" && smStatus.Status == "done"
}

func getStandbyClusterConfiguration(cr *patroniv1.PatroniCore) map[string]interface{} {
	standbyCluster := cr.Spec.Patroni.StandbyCluster
	return GetStandbyClusterConfigurationWithHost(cr, standbyCluster.Host, standbyCluster.Port)
}

func GetStandbyClusterConfigurationWithHost(cr *patroniv1.PatroniCore, host string, port int) map[string]interface{} {
	standbyClusterConfiguration := map[string]interface{}{
		"host":                   host,
		"port":                   port,
		"create_replica_methods": []string{"basebackup"},
	}
	if IsDrPermanentSlotEnabled(cr) {
		standbyClusterConfiguration["primary_slot_name"] = GetDrPermanentSlotName(cr)
	} else if IsDrPermanentSlotDisabled(cr) {
		standbyClusterConfiguration["primary_slot_name"] = nil
	}

	if cr.Spec.PgBackRest != nil {
		standbyClusterConfiguration["create_replica_methods"] = []string{"pgbackrest", "basebackup"}
		standbyClusterConfiguration["restore_command"] = GetCommandForPgbackrest(cr, constants.PgBackRestRestoreCommand)
	}

	return standbyClusterConfiguration
}

func GetCommandForPgbackrest(cr *patroniv1.PatroniCore, command string) string {
	if IsStandbyClusterConfigurationExist(cr) {
		if cr.Spec.PgBackRest.DRS3.Bucket != "" {
			return fmt.Sprintf(`%s --repo=2`, command)
		}
	}
	return command
}

func updateStandbyClusterSettings(configMap *corev1.ConfigMap, settings interface{}, configMapKey string) (*corev1.ConfigMap, error) {

	var config map[string]interface{}
	err := yaml.Unmarshal([]byte(configMap.Data[configMapKey]), &config)
	if err != nil {
		logger.Error("Could not unmarshal patroni config map", zap.Error(err))
		return configMap, fmt.Errorf("could not unmarshal patroni config map: %w", err)
	}

	if config == nil {
		logger.Error("Config map is nil after unmarshal")
		return configMap, fmt.Errorf("config map is nil after unmarshal")
	}

	bootstrap, ok := config["bootstrap"].(map[interface{}]interface{})
	if !ok || bootstrap == nil {
		logger.Error("Config map missing 'bootstrap' section or wrong type")
		return configMap, fmt.Errorf("config map missing 'bootstrap' section or wrong type")
	}

	dcs, ok := bootstrap["dcs"].(map[interface{}]interface{})
	if !ok || dcs == nil {
		logger.Error("Config map missing 'bootstrap.dcs' section or wrong type")
		return configMap, fmt.Errorf("config map missing 'bootstrap.dcs' section or wrong type")
	}

	dcs["standby_cluster"] = settings

	result, err := yaml.Marshal(config)
	if err != nil {
		logger.Error("Could not marshal patroni config map", zap.Error(err))
		return configMap, fmt.Errorf("could not marshal patroni config map: %w", err)
	}
	configMap.Data[configMapKey] = string(result)
	return configMap, nil
}

var validSlotName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)

func IsDrPermanentSlotEnabled(cr *patroniv1.PatroniCore) bool {
	return cr.Spec != nil && cr.Spec.Patroni != nil && cr.Spec.Patroni.DrPermanentSlot != nil && *cr.Spec.Patroni.DrPermanentSlot
}

func IsDrPermanentSlotDisabled(cr *patroniv1.PatroniCore) bool {
	return cr.Spec != nil && cr.Spec.Patroni != nil && cr.Spec.Patroni.DrPermanentSlot != nil && !*cr.Spec.Patroni.DrPermanentSlot
}

func ValidateSlotName(slotName string) error {
	if !validSlotName.MatchString(slotName) {
		return fmt.Errorf("invalid DR slot name %q: use 1-63 lowercase letters, digits, or underscores, or change patroni.clusterName", slotName)
	}
	return nil
}

func GetDrPermanentSlotName(cr *patroniv1.PatroniCore) string {
	return util.GetPatroniClusterName(cr.Spec.Patroni.ClusterName)
}

func GetPermanentSlot(slotName string, patroniUrl string) (bool, PermanentSlot, error) {
	config, err := getPatroniDynamicConfig(patroniUrl)
	if err != nil {
		return false, PermanentSlot{}, err
	}
	slots, ok := config["slots"].(map[string]interface{})
	if !ok {
		if config["slots"] != nil {
			return false, PermanentSlot{}, fmt.Errorf("invalid slots in Patroni configuration")
		}
		return false, PermanentSlot{}, nil
	}
	value, found := slots[slotName]
	if !found {
		return false, PermanentSlot{}, nil
	}
	return true, parsePermanentSlot(value), nil
}

func ClearStandbyPrimarySlotName(patroniUrl string) error {
	config, err := getPatroniDynamicConfig(patroniUrl)
	if err != nil {
		return err
	}
	standby, ok := config["standby_cluster"].(map[string]interface{})
	if !ok || standby["primary_slot_name"] == nil {
		return nil
	}
	logger.Info("Clear primary_slot_name in the existing standby_cluster configuration")
	return patchPatroniDynamicConfig(map[string]interface{}{
		"standby_cluster": map[string]interface{}{"primary_slot_name": nil},
	}, patroniUrl)
}

func getPatroniDynamicConfig(patroniUrl string) (map[string]interface{}, error) {
	configUrl := patroniConfigUrl(patroniUrl)
	var body []byte
	err := wait.PollUntilContextTimeout(context.Background(), time.Second, configRequestTimeout, true, func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, configUrl, nil)
		if err != nil {
			return false, err
		}
		resp, err := configRequestClient.Do(req)
		if err != nil {
			logger.Warn("Cannot read Patroni config, retrying", zap.Error(err))
			return false, nil
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			logger.Warn(fmt.Sprintf("Cannot read Patroni config: status %d, retrying", resp.StatusCode))
			return false, nil
		}
		if body, err = io.ReadAll(resp.Body); err != nil {
			logger.Warn("Cannot read Patroni config response, retrying", zap.Error(err))
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("cannot read Patroni config from %s: %w", configUrl, err)
	}

	var config map[string]interface{}
	if err = json.Unmarshal(body, &config); err != nil {
		return nil, fmt.Errorf("cannot parse Patroni config: %w", err)
	}
	return config, nil
}

func parsePermanentSlot(value interface{}) PermanentSlot {
	switch definition := value.(type) {
	case nil:
		return PermanentSlot{Type: SlotTypePhysical}
	case map[string]interface{}:
		defaultType := SlotTypePhysical
		if permanentSlotField(definition, "database", "") != "" && permanentSlotField(definition, "plugin", "") != "" {
			defaultType = "logical"
		}
		return PermanentSlot{
			Type:        permanentSlotField(definition, "type", defaultType),
			ClusterType: permanentSlotField(definition, "cluster_type", ""),
		}
	default:
		return PermanentSlot{Type: slotTypeUnknown}
	}
}

func permanentSlotField(definition map[string]interface{}, key string, absent string) string {
	value, ok := definition[key]
	if !ok {
		return absent
	}
	if s, ok := value.(string); ok {
		return s
	}
	return slotTypeUnknown
}

func AddPermanentPhysicalSlot(slotName string, patroniUrl string) error {
	logger.Info(fmt.Sprintf("Add permanent physical slot %s in Patroni config", slotName))
	return patchPatroniDynamicConfig(map[string]interface{}{
		"slots": map[string]interface{}{
			slotName: map[string]interface{}{"type": SlotTypePhysical},
		},
	}, patroniUrl)
}

func RemovePermanentSlot(slotName string, patroniUrl string) error {
	logger.Info(fmt.Sprintf("Remove permanent slot %s from Patroni config", slotName))
	return patchPatroniDynamicConfig(map[string]interface{}{
		"slots": map[string]interface{}{slotName: nil},
	}, patroniUrl)
}

func patchPatroniDynamicConfig(values map[string]interface{}, patroniUrl string) error {
	if len(values) == 0 {
		return nil
	}
	payload, err := json.Marshal(values)
	if err != nil {
		return err
	}
	var lastErr error
	pollErr := wait.PollUntilContextTimeout(context.Background(), time.Second, configRequestTimeout, true,
		func(ctx context.Context) (bool, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPatch, patroniConfigUrl(patroniUrl),
				bytes.NewReader(payload))
			if err != nil {
				return false, err
			}
			req.Header.Set("Content-Type", "application/json")
			AddPatroniBasicAuth(req)
			resp, err := configRequestClient.Do(req)
			if err != nil {
				lastErr = err
				logger.Warn("Cannot patch Patroni config, retrying", zap.Error(err))
				return false, nil
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode == http.StatusOK {
				return true, nil
			}
			respBody, _ := io.ReadAll(resp.Body)
			lastErr = fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
			if resp.StatusCode == http.StatusConflict || resp.StatusCode >= http.StatusInternalServerError {
				logger.Warn("Patroni rejected config patch, retrying", zap.Error(lastErr))
				return false, nil
			}
			return false, lastErr
		})
	if pollErr != nil {
		if lastErr != nil {
			return fmt.Errorf("cannot patch Patroni config at %s: %w", patroniConfigUrl(patroniUrl), lastErr)
		}
		return fmt.Errorf("cannot patch Patroni config at %s: %w", patroniConfigUrl(patroniUrl), pollErr)
	}
	return nil
}

func patroniConfigUrl(patroniUrl string) string {
	return strings.TrimSuffix(patroniUrl, "/") + "/config"
}

func UpdatePostgreSQLParams(patroni *patroniv1.Patroni, patroniUrl string, pgVersion int64) error {
	postgreSQLParams := map[string]interface{}{}
	for _, param := range patroni.PostgreSQLParams {
		param = strings.Replace(param, "=", ":", 1)
		splittedParam := strings.Split(param, ":")
		value := strings.Replace(param, splittedParam[0]+":", "", 1)
		splittedParam[0] = strings.TrimSpace(splittedParam[0])
		value = strings.TrimSpace(value)
		postgreSQLParams[splittedParam[0]] = value
	}

	if _, isMapContainsKey := postgreSQLParams["password_encryption"]; isMapContainsKey {
		logger.Info("Password encryption property set by CR")
	} else {
		postgreSQLParams["password_encryption"] = constants.PasswordEncryption
	}

	if pgVersion > 0 {
		setMd5PasswordWarnings(postgreSQLParams, pgVersion)
	}

	postgreSQL := map[string]interface{}{}

	if err := updateOutputPluginLibraries(postgreSQLParams); err != nil {
		logger.Error("Failed to update output plugin libraries", zap.Error(err))
	}

	postgreSQL["parameters"] = postgreSQLParams
	postgreSQL["pg_hba"] = getPgHba(patroni.PgHba)
	postgreSQL["use_slots"] = patroni.UseSlots

	patchData := map[string]interface{}{
		"postgresql": postgreSQL,
	}

	if err := UpdatePatroniConfig(patchData, patroniUrl); err != nil {
		logger.Error("Failed to patch postgresql params via patroni", zap.Error(err))
		return err
	}
	return nil
}

func updateOutputPluginLibraries(postgreSQLParams map[string]interface{}) error {
	outputPlugins := slices.Clone(outputPluginsDefault)
	for key, value := range postgreSQLParams {
		if key == "shared_preload_libraries" {
			sharedPreloadLibraries := strings.Split(value.(string), ",")
			for _, library := range sharedPreloadLibraries {
				library = strings.TrimSpace(library)
				if outputPlugin, ok := outputPluginMap[library]; ok {
					outputPlugins = append(outputPlugins, outputPlugin)
				}
			}
			break
		}
	}
	postgreSQLParams["output_plugin_libraries"] = strings.Join(outputPlugins, ", ")
	return nil
}

func UpdatePatroniParams(patroni *patroniv1.Patroni, patroniUrl string) error {
	patroniLParams := map[string]interface{}{}
	for _, param := range patroni.PatroniParams {
		param = strings.Replace(param, "=", ":", 1)
		splittedParam := strings.Split(param, ":")
		splittedParam[0] = strings.TrimSpace(splittedParam[0])
		splittedParam[1] = strings.TrimSpace(splittedParam[1])
		patroniLParams[splittedParam[0]] = splittedParam[1]
	}

	if err := UpdatePatroniConfig(patroniLParams, patroniUrl); err != nil {
		logger.Error("Failed to patch patroni params via patroni", zap.Error(err))
		return err
	}
	return nil
}

func getPgHba(newHba []string) []string {
	if len(newHba) > 0 {
		return append(newHba, constants.PgHba...)
	}
	return constants.PgHba
}

func UpdatePatroniConfig(values map[string]interface{}, patroniUrl string) error {
	if len(values) == 0 {
		return nil
	}
	if err := patchPatroniDynamicConfig(values, patroniUrl); err != nil {
		return err
	}

	patroniHosts, err := getPatroniHosts(patroniUrl)
	if err != nil {
		return err
	}
	logger.Info(fmt.Sprintf("Patroni nodes %v", patroniHosts))
	time.Sleep(10 * time.Second)
	for _, host := range patroniHosts {
		if err = restartIfPending(host); err != nil {
			logger.Error("Check if restart is required failed", zap.Error(err))
			return err
		}
	}

	return nil
}

func getPatroniHosts(patroniUrl string) ([]string, error) {
	hosts := make([]string, 0, 2)
	response := ClusterResponse{}
	if retryError := wait.PollUntilContextTimeout(context.Background(), time.Second, 1*time.Minute, true, func(ctx context.Context) (done bool, err error) {
		resp, err := http.Get(patroniUrl + "cluster")
		if err != nil {
			logger.Error(fmt.Sprintf("cannot receive patroni hosts, get resp %v", resp), zap.Error(err))
			return false, nil
		}
		if resp.StatusCode == http.StatusOK {
			if err = json.NewDecoder(resp.Body).Decode(&response); err != nil {
				logger.Error("Obtain patroni hosts: response decode failed", zap.Error(err))
				return false, nil
			}
			for _, m := range response.Members {
				host, ok := m["host"]
				if !ok {
					hosts = make([]string, 0, 2)
					return false, nil
				}
				url := fmt.Sprintf("http://%s:8008/", host)
				hosts = append(hosts, url)
			}
			return len(hosts) > 0, nil
		}
		return false, nil
	}); retryError != nil {
		logger.Error("Number of retries exceeded, giving up", zap.Error(retryError))
		return nil, retryError
	}

	return hosts, nil
}

func restartIfPending(patroniUrl string) error {
	return wait.PollUntilContextTimeout(context.Background(), 10*time.Second, 120*time.Minute, true, func(ctx context.Context) (done bool, err error) {
		resp, err := http.Get(patroniUrl + "patroni")
		if err != nil {
			logger.Error("Get request to patroni failed, retrying", zap.Error(err))
			return false, nil
		}
		defer func() {
			_ = resp.Body.Close()
		}()
		if resp.StatusCode != http.StatusOK {
			logger.Info(fmt.Sprintf("retrying, statusCode: %d, status: %s, retrying", resp.StatusCode, resp.Status))
			return false, nil
		}
		responseAsJson := map[string]interface{}{}
		if err = json.NewDecoder(resp.Body).Decode(&responseAsJson); err != nil {
			logger.Error("Check if restart is required: response decode failed", zap.Error(err))
			return false, nil
		} else {
			logger.Info("Check if restart is required: proceeding with pending_restart check")
			pendingRestart, ok := responseAsJson["pending_restart"]
			if ok && pendingRestart.(bool) {
				logger.Info("restartPending, will schedule restart of patroni")
				resp, err = patroniPost(&http.Client{}, patroniUrl+"restart", nil)
				defer func() {
					_ = resp.Body.Close()
				}()
				if err == nil && resp.StatusCode == http.StatusOK {
					logger.Info("restart successful, exiting")
					return true, nil
				}
			} else {
				logger.Info("Check if restart is required: pending_restart is empty")
				return true, nil
			}
			return false, nil
		}
	})
}

func AddEtcdSettings(cr *patroniv1.PatroniCore, configMap *corev1.ConfigMap, configMapKey string) {
	logger.Info("Apply standby cluster configuration in patroni template config map")
	EtcdConfiguration := getEtcdConfiguration(cr)
	UpdatePatroniConfigMap(configMap, EtcdConfiguration, cr.Spec.Patroni.Dcs.Type, configMapKey)
}

func AddTagsSettings(cr *patroniv1.PatroniCore, configMap *corev1.ConfigMap, configMapKey string) {
	logger.Info("Apply standby cluster configuration in patroni template config map")
	tagsConfiguration := getTagsConfiguration(cr)
	UpdatePatroniConfigMap(configMap, tagsConfiguration, "tags", configMapKey)

}

func getEtcdConfiguration(cr *patroniv1.PatroniCore) map[string]interface{} {
	etcdClusterConfiguration := map[string]interface{}{
		"hosts": cr.Spec.Patroni.Dcs.Hosts,
	}
	return etcdClusterConfiguration
}

func getTagsConfiguration(cr *patroniv1.PatroniCore) map[string]string {
	tagsConfiguration := cr.Spec.Patroni.Tags
	return tagsConfiguration
}

func UpdatePatroniConfigMap(configMap *corev1.ConfigMap, settings interface{}, key string, configMapKey string) *corev1.ConfigMap {
	var config map[string]interface{}
	err := yaml.Unmarshal([]byte(configMap.Data[configMapKey]), &config)
	if err != nil {
		logger.Error("Could not unmarshal patroni config map", zap.Error(err))
	}
	delete(config, "kubernetes")

	config[key] = settings
	result, err := yaml.Marshal(config)
	if err != nil {
		logger.Error("Could not marshal patroni config map", zap.Error(err))
	}
	configMap.Data[configMapKey] = string(result)
	return configMap
}

func GenerateLDAPConfig(cr *patroniv1.PatroniCore) []string {

	ldapServer := cr.Spec.Ldap.Server
	ldapPort := cr.Spec.Ldap.Port
	ldapBasedn := cr.Spec.Ldap.BaseDN
	ldapBinddn := cr.Spec.Ldap.BindDN
	ldapBindpasswd := cr.Spec.Ldap.BindPasswd
	ldapSearchAttribute := cr.Spec.Ldap.LdapSearchAttr

	return []string{
		fmt.Sprintf(
			"host all +pgadminrole 0.0.0.0/0 ldap ldapserver=%s ldapport=%v ldapbasedn=\"%s\" ldapbinddn=\"%s\" ldapbindpasswd=\"%s\" ldapsearchattribute=\"%s\"",
			ldapServer, ldapPort, ldapBasedn, ldapBinddn, ldapBindpasswd, ldapSearchAttribute,
		),
	}
}

func Switchover(patroniURL, leader string) error {
	body := map[string]string{"leader": leader}

	data, err := json.Marshal(body)
	if err != nil {
		return err
	}

	resp, err := patroniPost(http.DefaultClient, patroniURL+"switchover", bytes.NewBuffer(data))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK ||
		resp.StatusCode >= http.StatusMultipleChoices {

		responseBody, _ := io.ReadAll(resp.Body)

		return fmt.Errorf("patroni switchover failed: %s, response: %s", resp.Status, string(responseBody))
	}

	logger.Info(fmt.Sprintf("Patroni switchover from %s requested successfully", leader))

	return nil
}

func UpdateKubernetesSettings(configMap *corev1.ConfigMap, labelValue string, configMapKey string) (*corev1.ConfigMap, error) {
	var config map[string]interface{}
	if err := yaml.Unmarshal([]byte(configMap.Data[configMapKey]), &config); err != nil {
		logger.Error("Could not unmarshal patroni config map", zap.Error(err))
		return configMap, err
	}

	kubernetes, ok := config["kubernetes"].(map[interface{}]interface{})
	if !ok {
		err := fmt.Errorf("invalid kubernetes configuration")
		logger.Error(err.Error())
		return configMap, err
	}

	kubernetes["leader_label_value"] = labelValue

	result, err := yaml.Marshal(config)
	if err != nil {
		logger.Error("Could not marshal patroni config map", zap.Error(err))
		return configMap, err
	}

	configMap.Data[configMapKey] = string(result)
	return configMap, nil
}

func ParseMajorVersion(version string) (int64, error) {
	version = strings.TrimSpace(version)
	match := regexp.MustCompile(`^(\d+)`).FindStringSubmatch(version)
	if match == nil {
		return 0, fmt.Errorf("cannot parse postgresql version %q", version)
	}
	return strconv.ParseInt(match[1], 10, 64)
}

func setMd5PasswordWarnings(postgreSQLParams map[string]interface{}, pgVersion int64) {
	if pgVersion < constants.Md5PasswordWarningsSupported {
		return
	}
	if _, isMapContainsKey := postgreSQLParams[constants.Md5PasswordWarnings]; isMapContainsKey {
		logger.Info("MD5 password warnings property set by CR")
		return
	}
	postgreSQLParams[constants.Md5PasswordWarnings] = "off"
}
