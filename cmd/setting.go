package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/service"

	"github.com/shirou/gopsutil/v4/net"
)

func resetSetting() error {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}

	settingService := service.SettingService{}
	err = settingService.ResetSettings()
	if err != nil {
		return fmt.Errorf("reset settings: %w", err)
	}
	fmt.Println("reset setting success")
	return nil
}

func updateSetting(port int, path string, subPort int, subPath string, webDomain string, subDomain string, webCertFile string, webKeyFile string, subCertFile string, subKeyFile string, clearWebTLS bool, clearSubTLS bool) error {
	if err := validateSettingUpdateInputs(path, subPath, webCertFile, webKeyFile, subCertFile, subKeyFile); err != nil {
		return err
	}
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}

	settingService := service.SettingService{}
	oldWebPort, err := settingService.GetPort()
	if err != nil {
		return fmt.Errorf("get current panel port: %w", err)
	}
	oldSubPort, err := settingService.GetSubPort()
	if err != nil {
		return fmt.Errorf("get current subscription port: %w", err)
	}
	updates := make(map[string]string)
	labels := make(map[string]string)
	set := func(key, label, value string) {
		updates[key] = value
		labels[key] = label
	}
	if port > 0 {
		set("webPort", "set port", fmt.Sprintf("%d", port))
	}
	if path != "" {
		set("webPath", "set path", path)
	}
	if subPort > 0 {
		set("subPort", "set sub port", fmt.Sprintf("%d", subPort))
	}
	if subPath != "" {
		set("subPath", "set sub path", subPath)
	}
	if webDomain != "" {
		set("webDomain", "set panel domain", strings.TrimSpace(webDomain))
	}
	if subDomain != "" {
		set("subDomain", "set subscription domain", subDomain)
	}
	if webCertFile != "" {
		set("webCertFile", "set web cert file", webCertFile)
	}
	if webKeyFile != "" {
		set("webKeyFile", "set web key file", webKeyFile)
	}
	if subCertFile != "" {
		set("subCertFile", "set subscription cert file", subCertFile)
	}
	if subKeyFile != "" {
		set("subKeyFile", "set subscription key file", subKeyFile)
	}
	if clearWebTLS {
		set("webCertFile", "clear web cert file", "")
		set("webKeyFile", "clear web key file", "")
	}
	if clearSubTLS {
		set("subCertFile", "clear subscription cert file", "")
		set("subKeyFile", "clear subscription key file", "")
	}
	if err := settingService.SaveValuesAtomic(updates); err != nil {
		return fmt.Errorf("save settings atomically: %w", err)
	}
	for _, key := range []string{"webPort", "webPath", "subPort", "subPath", "webDomain", "subDomain", "webCertFile", "webKeyFile", "subCertFile", "subKeyFile"} {
		if label, ok := labels[key]; ok {
			fmt.Println(label + " success")
		}
	}

	currentWebPort, err := settingService.GetPort()
	if err != nil {
		return fmt.Errorf("get panel port after update: %w", err)
	}
	currentSubPort, err := settingService.GetSubPort()
	if err != nil {
		return fmt.Errorf("get subscription port after update: %w", err)
	}
	if currentWebPort != oldWebPort || currentSubPort != oldSubPort {
		if err := settingService.SyncManagedPanelPortForwarding(oldWebPort, currentWebPort, oldSubPort, currentSubPort); err != nil {
			rollbackValues := make(map[string]string, 2)
			if currentWebPort != oldWebPort {
				rollbackValues["webPort"] = fmt.Sprintf("%d", oldWebPort)
			}
			if currentSubPort != oldSubPort {
				rollbackValues["subPort"] = fmt.Sprintf("%d", oldSubPort)
			}
			rollbackErr := settingService.SaveValuesAtomic(rollbackValues)
			if rollbackErr != nil {
				return errors.Join(fmt.Errorf("sync panel port forwarding: %w", err), fmt.Errorf("rollback panel ports: %w", rollbackErr))
			}
			return fmt.Errorf("sync panel port forwarding: %w", err)
		} else {
			fmt.Println("sync panel port forwarding success")
		}
	}
	return nil
}

func validateSettingUpdateInputs(path, subPath, webCertFile, webKeyFile, subCertFile, subKeyFile string) error {
	for _, item := range []struct{ name, value string }{
		{name: "panel path", value: path},
		{name: "subscription path", value: subPath},
	} {
		if item.value == "" {
			continue
		}
		if err := config.ValidateRoutePathPrefix(config.NormalizeRoutePathPrefix(item.value)); err != nil {
			return fmt.Errorf("validate %s: %w", item.name, err)
		}
	}
	for _, item := range []struct{ name, value string }{
		{name: "panel certificate", value: webCertFile},
		{name: "panel key", value: webKeyFile},
		{name: "subscription certificate", value: subCertFile},
		{name: "subscription key", value: subKeyFile},
	} {
		if item.value == "" {
			continue
		}
		info, err := os.Stat(item.value)
		if err != nil {
			return fmt.Errorf("validate %s file %q: %w", item.name, item.value, err)
		}
		if info.IsDir() || info.Size() <= 0 {
			return fmt.Errorf("validate %s file %q: expected a non-empty file", item.name, item.value)
		}
	}
	return nil
}

func showSetting() error {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	settingService := service.SettingService{}
	allSetting, err := settingService.GetAllSetting()
	if err != nil {
		return fmt.Errorf("get current settings: %w", err)
	}
	if allSetting == nil {
		return fmt.Errorf("get current settings: no settings returned")
	}
	fmt.Println("Current panel settings:")
	fmt.Println("\tPanel port:\t", (*allSetting)["webPort"])
	fmt.Println("\tPanel path:\t", (*allSetting)["webPath"])
	if (*allSetting)["webListen"] != "" {
		fmt.Println("\tPanel IP:\t", (*allSetting)["webListen"])
	}
	if (*allSetting)["webDomain"] != "" {
		fmt.Println("\tPanel Domain:\t", (*allSetting)["webDomain"])
	}
	if (*allSetting)["webURI"] != "" {
		fmt.Println("\tPanel URI:\t", (*allSetting)["webURI"])
	}
	if (*allSetting)["webCertFile"] != "" {
		fmt.Println("\tPanel Cert:\t", (*allSetting)["webCertFile"])
	}
	if (*allSetting)["webKeyFile"] != "" {
		fmt.Println("\tPanel Key:\t", (*allSetting)["webKeyFile"])
	}
	fmt.Println()
	fmt.Println("Current subscription settings:")
	fmt.Println("\tSub port:\t", (*allSetting)["subPort"])
	fmt.Println("\tSub path:\t", (*allSetting)["subPath"])
	if (*allSetting)["subListen"] != "" {
		fmt.Println("\tSub IP:\t", (*allSetting)["subListen"])
	}
	if (*allSetting)["subDomain"] != "" {
		fmt.Println("\tSub Domain:\t", (*allSetting)["subDomain"])
	}
	if (*allSetting)["subURI"] != "" {
		fmt.Println("\tSub URI:\t", (*allSetting)["subURI"])
	}
	if (*allSetting)["subCertFile"] != "" {
		fmt.Println("\tSub Cert:\t", (*allSetting)["subCertFile"])
	}
	if (*allSetting)["subKeyFile"] != "" {
		fmt.Println("\tSub Key:\t", (*allSetting)["subKeyFile"])
	}
	return nil
}

func getPublicIP() string {
	return (&service.ServerService{}).GetPublicIP()
}

func getPanelURI() error {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	settingService := service.SettingService{}
	Port, err := settingService.GetPort()
	if err != nil {
		return fmt.Errorf("get panel port: %w", err)
	}
	BasePath, err := settingService.GetWebPath()
	if err != nil {
		return fmt.Errorf("get panel path: %w", err)
	}
	Listen, err := settingService.GetListen()
	if err != nil {
		return fmt.Errorf("get panel listen address: %w", err)
	}
	Domain, err := settingService.GetWebDomain()
	if err != nil {
		return fmt.Errorf("get panel domain: %w", err)
	}
	KeyFile, err := settingService.GetKeyFile()
	if err != nil {
		return fmt.Errorf("get panel key file: %w", err)
	}
	CertFile, err := settingService.GetCertFile()
	if err != nil {
		return fmt.Errorf("get panel certificate file: %w", err)
	}
	TLS := false
	if KeyFile != "" && CertFile != "" {
		TLS = true
	}
	Proto := ""
	if TLS {
		Proto = "https://"
	} else {
		Proto = "http://"
	}
	PortText := fmt.Sprintf(":%d", Port)
	if (Port == 443 && TLS) || (Port == 80 && !TLS) {
		PortText = ""
	}
	if len(Domain) > 0 {
		fmt.Println(Proto + Domain + PortText + BasePath)
		return nil
	}
	if len(Listen) > 0 {
		fmt.Println(Proto + Listen + PortText + BasePath)
		return nil
	}
	fmt.Println("Local address:")
	netInterfaces, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("enumerate network interfaces: %w", err)
	}
	for i := 0; i < len(netInterfaces); i++ {
		if interfaceIsUp(netInterfaces[i].Flags) {
			addrs := netInterfaces[i].Addrs
			for _, address := range addrs {
				IP := strings.Split(address.Addr, "/")[0]
				if strings.Contains(address.Addr, ".") {
					fmt.Println(Proto + IP + PortText + BasePath)
				} else if !strings.HasPrefix(address.Addr, "fe80::") {
					fmt.Println(Proto + "[" + IP + "]" + PortText + BasePath)
				}
			}
		}
	}
	pubIP := getPublicIP()
	if pubIP != "" {
		fmt.Printf("\nGlobal address:\n%s%s%s\n", Proto, pubIP, PortText+BasePath)
	}
	return nil
}

func interfaceIsUp(flags []string) bool {
	up, loopback := false, false
	for _, flag := range flags {
		if flag == "up" {
			up = true
		} else if flag == "loopback" {
			loopback = true
		}
	}
	return up && !loopback
}
