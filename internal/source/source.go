/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
// Package source reads the external on/off switch.
//
// Every kind of switch (an HTTP endpoint today; others later) implements the
// Source interface, so the controller never needs to know which kind it is
// talking to. To add a new kind: write a type with a Fetch method in this
// package, then teach the controller's buildSource function to create it.
package source

import "context"

// Value is what a switch can say.
type Value string

const (
	// On forces the target to run.
	On Value = "on"
	// Off forces the target to zero.
	Off Value = "off"
	// Auto leaves the decision to the schedule.
	Auto Value = "auto"
)

// Source is anything that can report the current value of a switch.
type Source interface {
	// Fetch reads the switch once. It returns an error if the switch could not
	// be reached or said something other than on, off or auto.
	Fetch(ctx context.Context) (Value, error)
}
