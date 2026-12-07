/**
* Copyright (c) 2023, WSO2 LLC. (https://www.wso2.com) All Rights Reserved.
*
* WSO2 LLC. licenses this file to you under the Apache License,
* Version 2.0 (the "License"); you may not use this file except
* in compliance with the License.
* You may obtain a copy of the License at
*
* http://www.apache.org/licenses/LICENSE-2.0
*
* Unless required by applicable law or agreed to in writing,
* software distributed under the License is distributed on an
* "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
* KIND, either express or implied. See the License for the
* specific language governing permissions and limitations
* under the License.
 */

package applications

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/wso2-extensions/identity-tools-cli/iamctl/pkg/applications/applicationAuthorizedApis"
	"github.com/wso2-extensions/identity-tools-cli/iamctl/pkg/utils"
)

func ImportAll(inputDirPath string) {

	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, "", "Importing applications...")
	importFilePath := filepath.Join(inputDirPath, utils.APPLICATIONS.String())
	exportAPIExists := utils.ExportAPIExists(utils.APPLICATIONS)
	applicationAuthorizedApis.InitIsSupported()

	if utils.IsResourceTypeExcluded(utils.APPLICATIONS) {
		return
	}
	if _, err := os.Stat(importFilePath); os.IsNotExist(err) {
		utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, "", "No applications to import.")
		return
	}

	if applicationAuthorizedApis.IsSupported {
		err := applicationAuthorizedApis.GetAPIResources()
		if err != nil {
			utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, "", fmt.Sprintf("Error retrieving API resource list: %s", err))
			utils.MarkResTypeFailure(utils.APPLICATIONS)
			return
		}
	}
	if err := InitDeployedRoleIds(); err != nil {
		utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, "", fmt.Sprintf("Error retrieving roles list: %s", err))
		utils.MarkResTypeFailure(utils.APPLICATIONS)
		return
	}

	deployedApps, err := getAppList()
	if err != nil {
		utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, "", fmt.Sprintf("Error retrieving applications list: %s", err))
		utils.MarkResTypeFailure(utils.APPLICATIONS)
		return
	}
	files, err := os.ReadDir(importFilePath)
	if err != nil {
		utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, "", fmt.Sprintf("Error reading applications directory: %s", err))
		utils.MarkResTypeFailure(utils.APPLICATIONS)
		return
	}
	if utils.TOOL_CONFIGS.AllowDelete {
		removeDeletedDeployedApps(files, deployedApps)
	}

	for _, file := range files {
		if file.IsDir() {
			continue
		}
		appFilePath := filepath.Join(importFilePath, file.Name())
		fileInfo := utils.GetFileInfo(appFilePath)
		appName := fileInfo.ResourceName

		if !utils.IsResourceExcluded(appName, utils.TOOL_CONFIGS.ApplicationConfigs) {
			appId := getAppId(appName, deployedApps)
			err := importApp(appId, appName, appFilePath, exportAPIExists)
			if err != nil {
				utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, appName, fmt.Sprintf("Error importing application: %s", err))
				utils.UpdateFailureSummary(utils.APPLICATIONS, appName)
			}
		}
	}

	if utils.IsResourceTypeExcluded(utils.ROLES) {
		utils.PrintLog(utils.LogLevelWarn, utils.APPLICATIONS, "", "Roles are excluded from import. Import Roles to propagate new application roles.")
	}
}

func importApp(appId, appName, importFilePath string, exportAPIExists bool) error {

	if appName == utils.CONSOLE || appName == utils.MY_ACCOUNT || appName == utils.CARBON_SP {
		utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "System application. Skipping import.")
		return nil
	}

	fileBytes, err := os.ReadFile(importFilePath)
	if err != nil {
		return fmt.Errorf("error when reading the file for application: %s", err)
	}

	appKeywordMapping := getAppKeywordMapping(appName)
	fileDataWithReplacedKeywords := utils.ReplaceKeywords(string(fileBytes), appKeywordMapping)
	modifiedFileData := utils.RemoveSecretMasks(fileDataWithReplacedKeywords)

	format, err := utils.FormatFromExtension(filepath.Ext(importFilePath))
	if err != nil {
		return fmt.Errorf("unsupported file format for application: %w", err)
	}

	var finalAppId string

	if exportAPIExists && appName != utils.RESIDENT_APP {
		modifiedFileData = string(removeAssociatedRoles([]byte(modifiedFileData)))
		if appId == "" {
			finalAppId, err = importApplication(appName, importFilePath, modifiedFileData, format)
		} else {
			err = updateApplication(appId, appName, importFilePath, modifiedFileData, format)
			finalAppId = appId
		}
	} else {
		var appMap map[string]interface{}
		appMap, err = utils.DeserializeToMap([]byte(modifiedFileData), format, utils.APPLICATIONS, "clientId", "realm", "issuer")
		if err != nil {
			return fmt.Errorf("error deserializing application: %w", err)
		}

		if appName == utils.RESIDENT_APP {
			return updateResidentApp(appMap)
		}

		delete(appMap, "id")
		if appId == "" {
			finalAppId, err = importAppWithCRUD(appName, appMap)
		} else {
			err = updateAppWithCRUD(appId, appName, appMap)
			finalAppId = appId
		}
	}

	if err != nil {
		return err
	}
	if err := applicationAuthorizedApis.ImportAPIs(finalAppId, appName, filepath.Dir(importFilePath)); err != nil {
		return fmt.Errorf("error importing authorized APIs: %w", err)
	}
	return nil
}

func importApplication(appName, importFilePath, modifiedFileData string, format utils.Format) (appId string, err error) {

	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Creating new application")
	resp, err := utils.SendImportRequest(importFilePath, modifiedFileData, utils.APPLICATIONS)
	if err != nil {
		return "", fmt.Errorf("error when importing application: %s", err)
	}
	defer resp.Body.Close()

	if oauthApp, err := isOauthApp(modifiedFileData, format); err != nil {
		fmt.Println("Failed to check if the applications is an OAuth app:", err.Error())
	} else if oauthSecretGiven, err := isOauthSecretGiven(modifiedFileData, format); err != nil {
		fmt.Println("Failed to check if oauthConsumerSecret is given:", err.Error())
	} else if oauthApp && !oauthSecretGiven {
		// Check if oauthConsumerSecret is given or else add an indicator to the summary informing a new secret is generated.
		utils.AddNewSecretIndicatorToSummary(appName)
	}

	location := resp.Header.Get("Location")
	if location == "" {
		return "", fmt.Errorf("no Location header in response")
	}
	appId = path.Base(location)
	utils.AddToIdentifierMap(utils.APPLICATIONS, appId, appName, utils.IMPORT)

	utils.UpdateSuccessSummary(utils.APPLICATIONS, utils.IMPORT)
	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Imported successfully")
	return appId, nil
}

func updateApplication(appId, appName, importFilePath, modifiedFileData string, format utils.Format) error {

	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Updating application")
	fileData, err := injectDeployedOAuthCredentials(appId, modifiedFileData, format)
	if err != nil {
		return fmt.Errorf("error injecting deployed OAuth credentials: %w", err)
	}

	err = utils.SendUpdateRequest(appId, importFilePath, fileData, utils.APPLICATIONS)
	if err != nil {
		return fmt.Errorf("error when updating application: %s", err)
	}

	utils.AddToIdentifierMap(utils.APPLICATIONS, appId, appName, utils.IMPORT)

	utils.UpdateSuccessSummary(utils.APPLICATIONS, utils.UPDATE)
	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Updated successfully")
	return nil
}

func importAppWithCRUD(appName string, appMap map[string]interface{}) (string, error) {

	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Creating new application")

	newSecretCreated, err := processInboundProtocolsForPost(appMap)
	if err != nil {
		return "", fmt.Errorf("error processing inbound protocols: %w", err)
	}

	delete(appMap, "applicationVersion")
	if err := removeAdditionalSpProperties(appMap); err != nil {
		return "", fmt.Errorf("error removing additional sp properties: %w", err)
	}
	if err := removeRoleClaimUri(appMap); err != nil {
		return "", fmt.Errorf("error clearing role claim uri: %w", err)
	}
	if err := removeAssociatedApplicationRoles(appMap); err != nil {
		return "", fmt.Errorf("error removing associated application roles: %w", err)
	}
	removeEmptyOutboundProvisioningIdps(appMap)

	body, err := json.Marshal(appMap)
	if err != nil {
		return "", fmt.Errorf("error marshalling application: %w", err)
	}

	resp, err := utils.SendPostRequest(utils.APPLICATIONS, body)
	if err != nil {
		return "", fmt.Errorf("error creating application: %w", err)
	}
	defer resp.Body.Close()

	if newSecretCreated {
		utils.AddNewSecretIndicatorToSummary(appName)
	}

	location := resp.Header.Get("Location")
	if location == "" {
		return "", fmt.Errorf("no Location header in response")
	}
	appId := path.Base(location)
	utils.AddToIdentifierMap(utils.APPLICATIONS, appId, appName, utils.IMPORT)

	utils.UpdateSuccessSummary(utils.APPLICATIONS, utils.IMPORT)
	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Imported successfully")
	return appId, nil
}

func updateAppWithCRUD(appId, appName string, appMap map[string]interface{}) error {

	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Updating application")

	localProtocolConfig, ok := appMap["inboundProtocolConfiguration"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("unexpected format for inboundProtocolConfiguration")
	}
	localProtocols, err := flattenInboundProtocols(localProtocolConfig)
	if err != nil {
		return fmt.Errorf("error processing inbound protocols: %w", err)
	}

	if err := filterAssociatedApplicationRoles(appMap); err != nil {
		return fmt.Errorf("error filtering associated application roles: %w", err)
	}
	if err := patchApplication(appId, appMap); err != nil {
		return fmt.Errorf("error updating application: %w", err)
	}

	if utils.TOOL_CONFIGS.AllowDelete {
		deployedRefs, err := getDeployedInboundProtocols(appId)
		if err != nil {
			return fmt.Errorf("error retrieving deployed inbound protocols: %w", err)
		}
		if err := removeDeletedInboundProtocols(appId, deployedRefs, localProtocols); err != nil {
			return fmt.Errorf("error removing deleted inbound protocols: %w", err)
		}
	}
	if err := updateInboundProtocols(appId, localProtocols); err != nil {
		return fmt.Errorf("error updating inbound protocols: %w", err)
	}

	utils.AddToIdentifierMap(utils.APPLICATIONS, appId, appName, utils.IMPORT)

	utils.UpdateSuccessSummary(utils.APPLICATIONS, utils.UPDATE)
	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, appName, "Updated successfully")
	return nil
}

func updateResidentApp(appMap map[string]interface{}) error {

	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, utils.RESIDENT_APP, "Updating Resident application")

	provConfig, ok := appMap["provisioningConfigurations"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("unsupported format for provisioningConfigurations")
	}
	if inbound, ok := provConfig["inboundProvisioning"].(map[string]interface{}); ok {
		if _, exists := inbound["proxyMode"]; !exists {
			inbound["proxyMode"] = false
		}
	}

	reqBody, err := json.Marshal(provConfig)
	if err != nil {
		return fmt.Errorf("error marshalling provisioning configurations: %w", err)
	}
	resp, err := utils.SendPutRequest(utils.APPLICATIONS, "resident", reqBody)
	if err != nil {
		return fmt.Errorf("error updating application: %w", err)
	}
	resp.Body.Close()

	utils.UpdateSuccessSummary(utils.APPLICATIONS, utils.UPDATE)
	utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, utils.RESIDENT_APP, "Updated successfully")
	return nil
}

func patchApplication(appId string, appMap map[string]interface{}) error {

	delete(appMap, "inboundProtocolConfiguration")
	delete(appMap, "isManagementApp")
	if err := removeAdditionalSpProperties(appMap); err != nil {
		return fmt.Errorf("error removing additional sp properties: %w", err)
	}
	if err := removeRoleClaimUri(appMap); err != nil {
		return fmt.Errorf("error clearing role claim uri: %w", err)
	}
	removeEmptyOutboundProvisioningIdps(appMap)

	body, err := json.Marshal(appMap)
	if err != nil {
		return fmt.Errorf("error marshalling application: %w", err)
	}
	resp, err := utils.SendPatchRequest(utils.APPLICATIONS, appId, body)
	if err != nil {
		return err
	}
	resp.Body.Close()

	return nil
}

func updateInboundProtocols(appId string, localProtocols []map[string]interface{}) error {

	for _, protocolMap := range localProtocols {
		protocolPath, err := processInboundProtocolForUpdate(appId, protocolMap)
		if err != nil {
			return fmt.Errorf("error processing protocol: %w", err)
		}
		protocolBody, err := json.Marshal(protocolMap)
		if err != nil {
			return fmt.Errorf("error marshalling protocol %s: %w", protocolPath, err)
		}

		resp, err := utils.SendPutRequest(utils.APPLICATIONS, appId+"/inbound-protocols/"+protocolPath, protocolBody)
		if err != nil {
			return fmt.Errorf("error updating protocol %s: %w", protocolPath, err)
		}
		resp.Body.Close()
	}
	return nil
}

func removeDeletedDeployedApps(localFiles []os.DirEntry, deployedApps []Application) {

	localAppNames := make(map[string]struct{})
	for _, file := range localFiles {
		localAppNames[utils.GetFileInfo(file.Name()).ResourceName] = struct{}{}
	}

	for _, app := range deployedApps {
		if _, existsLocally := localAppNames[app.Name]; existsLocally {
			continue
		}

		if utils.IsResourceExcluded(app.Name, utils.TOOL_CONFIGS.ApplicationConfigs) ||
			app.Name == utils.CONSOLE || app.Name == utils.MY_ACCOUNT || app.Name == utils.CARBON_SP {
			utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, app.Name, "Excluded from deletion.")
			continue
		}
		if isToolMgt, err := isToolMgtApp(app.Id); err != nil {
			utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, app.Name, fmt.Sprintf("Error checking if application is the tool management app: %s", err.Error()))
			utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, app.Name, "Excluded from deletion.")
			continue
		} else if isToolMgt {
			utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, app.Name, "Tool Management App. Excluded from deletion.")
			continue
		}

		utils.PrintLog(utils.LogLevelInfo, utils.APPLICATIONS, app.Name, "Not found locally. Deleting app.")
		err := utils.SendDeleteRequest(app.Id, utils.APPLICATIONS)
		if err != nil {
			utils.UpdateFailureSummary(utils.APPLICATIONS, app.Name)
			utils.PrintLog(utils.LogLevelError, utils.APPLICATIONS, app.Name, fmt.Sprintf("Error deleting application: %s", err))
		}
		utils.UpdateSuccessSummary(utils.APPLICATIONS, utils.DELETE)
	}
}

func removeDeletedInboundProtocols(appId string, deployedRefs []inboundProtocolRef, localProtocols []map[string]interface{}) error {

	localTypes := make(map[string]struct{})
	for _, p := range localProtocols {
		t, ok := p["_type"].(string)
		if !ok {
			return fmt.Errorf("unexpected format for _type in inbound protocol")
		}
		localTypes[t] = struct{}{}
	}

	for _, ref := range deployedRefs {
		if _, existsLocally := localTypes[path.Base(ref.Self)]; existsLocally {
			continue
		}
		protocolPath := path.Base(ref.Self)
		if _, unsupported := unsupportedInboundProtocols[protocolPath]; unsupported {
			continue
		}
		if err := utils.SendDeleteRequest(appId+"/inbound-protocols/"+protocolPath, utils.APPLICATIONS); err != nil {
			return fmt.Errorf("error deleting inbound protocol %s: %w", protocolPath, err)
		}
	}
	return nil
}
