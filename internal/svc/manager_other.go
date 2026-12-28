//go:build !windows && !linux && !darwin

package svc

import "fmt"

func Install(s Spec) (Status, error)   { return Status{}, fmt.Errorf("service management not supported on this OS") }
func Uninstall(s Spec) error           { return fmt.Errorf("service management not supported on this OS") }
func Start(s Spec) (Status, error)     { return Status{}, fmt.Errorf("service management not supported on this OS") }
func Stop(s Spec) error                { return fmt.Errorf("service management not supported on this OS") }
func Restart(s Spec) (Status, error)   { return Status{}, fmt.Errorf("service management not supported on this OS") }
func GetStatus(s Spec) (Status, error) { return Status{}, fmt.Errorf("service management not supported on this OS") }
