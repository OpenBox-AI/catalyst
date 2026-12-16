package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
)

func inventoryProtectionTasks(home, openboxHome string) ([]protectionService, error) {
	var services []protectionService
	for _, spec := range protectionServices() {
		path := laneservice.WindowsTaskPath(home, spec.Label)
		if path == "" {
			continue
		}
		task, err := laneservice.WindowsSnapshotTask(home, spec.Label)
		if err != nil {
			return nil, err
		}
		if !task.Exists {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("missing Windows task for the %s descriptor", spec.Label)
			}
			continue
		}
		digest, err := protectionUnitDigest(path)
		if err != nil {
			return nil, err
		}
		config, err := laneservice.ReadWindowsTaskConfig(path)
		if err != nil {
			return nil, err
		}
		if !protectionTaskMatchesHome(config, openboxHome) {
			return nil, fmt.Errorf("the %s scheduled task belongs to a different OpenBox home", spec.Label)
		}
		address, err := protectionAddressFromArgs(spec.Label, config.Args)
		if err != nil {
			return nil, err
		}
		if task.Running && !task.Enabled {
			return nil, fmt.Errorf("the disabled %s task is still running", spec.Label)
		}
		services = append(services, protectionService{
			Name: spec.Label, Digest: digest, Loaded: task.Running, Address: address, Task: &task,
		})
	}
	return services, nil
}

func protectionTaskMatchesHome(config laneservice.WindowsTaskConfig, openboxHome string) bool {
	taskHome := config.Env["OPENBOX_HOME"]
	return taskHome != "" && strings.EqualFold(filepath.Clean(taskHome), filepath.Clean(openboxHome))
}

func (service protectionService) retainedTask(home string) (laneservice.WindowsTaskState, error) {
	var empty laneservice.WindowsTaskState
	path := laneservice.WindowsTaskPath(home, service.Name)
	if path == "" || service.Task == nil || !service.Task.Exists {
		return empty, errors.New("invalid retained OpenBox scheduled task")
	}
	digest, err := protectionUnitDigest(path)
	if err != nil || digest != service.Digest {
		return empty, fmt.Errorf("the %s scheduled task descriptor changed", service.Name)
	}
	return laneservice.WindowsRetainedTask(home, service.Name, *service.Task)
}

func (s *protectionRecord) pauseTasks(home string) error {
	for _, service := range s.Services {
		task, err := service.retainedTask(home)
		if err != nil {
			return err
		}
		if !task.Enabled && !task.Running {
			continue
		}
		if _, err := laneservice.WindowsQuiesceTaskForRecovery(home, service.Name, *service.Task, nil); err != nil {
			return fmt.Errorf("pause %s scheduled task: %w", service.Name, err)
		}
	}
	return s.verifyPausedTasks(home)
}

func (s *protectionRecord) verifyPausedTasks(home string) error {
	for _, service := range s.Services {
		task, err := service.retainedTask(home)
		if err != nil {
			return err
		}
		if task.Enabled || task.Running {
			return fmt.Errorf("the %s scheduled task has not stopped or could start at sign-in", service.Name)
		}
	}
	return nil
}

func (s *protectionRecord) resumeTasks(home string, afterRoutes bool) error {
	for _, service := range s.Services {
		scanner := service.Name == scannerUnitSpec().Label
		if afterRoutes != scanner {
			continue
		}
		current, err := service.retainedTask(home)
		if err != nil {
			return err
		}
		if current.Enabled != service.Task.Enabled || current.Running != service.Task.Running {
			if !scanner && service.Task.Running && !current.Running {
				if busy, _ := portOccupied(service.Address); busy {
					return fmt.Errorf("the %s listen address is already in use", service.Name)
				}
			}
			if err := laneservice.WindowsResumeTask(home, service.Name, *service.Task); err != nil {
				return fmt.Errorf("resume %s scheduled task: %w", service.Name, err)
			}
			current, err = service.retainedTask(home)
			if err != nil || current.Enabled != service.Task.Enabled || current.Running != service.Task.Running {
				return fmt.Errorf("the %s scheduled task did not restore its prior state", service.Name)
			}
		}
		if !current.Running {
			continue
		}
		if scanner {
			if err := waitForScannerFn(laneIdentity{}, service.Address, gatewayReadyTimeout); err != nil {
				return fmt.Errorf("the scanner could not prove readiness: %w", err)
			}
		} else if !waitForListenerFn(service.Address, gatewayReadyTimeout) ||
			!windowsProtectionListenerOwned(home, service.Name, service.Address) {
			return fmt.Errorf("the %s scheduled task does not own its listener", service.Name)
		}
	}
	return nil
}
