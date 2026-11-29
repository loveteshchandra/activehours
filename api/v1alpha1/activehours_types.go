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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// Weekday is a three-letter day of the week.
// +kubebuilder:validation:Enum=Mon;Tue;Wed;Thu;Fri;Sat;Sun
type Weekday string

// State says whether the target is currently meant to be running.
// +kubebuilder:validation:Enum=Active;Inactive
type State string

const (
	// StateActive means the target should be running.
	StateActive State = "Active"
	// StateInactive means the target should be scaled to zero.
	StateInactive State = "Inactive"
)

// OverrideType names a kind of external switch.
// +kubebuilder:validation:Enum=http
type OverrideType string

const (
	// OverrideTypeHTTP reads the switch from an HTTP endpoint.
	OverrideTypeHTTP OverrideType = "http"
)

// OverrideValue is what an external switch can say.
// +kubebuilder:validation:Enum=on;off;auto
type OverrideValue string

const (
	// OverrideOn forces the target to run, whatever the schedule says.
	OverrideOn OverrideValue = "on"
	// OverrideOff forces the target to zero, whatever the schedule says.
	OverrideOff OverrideValue = "off"
	// OverrideAuto leaves the decision to the schedule.
	OverrideAuto OverrideValue = "auto"
)

// DecidedBy says which input produced the current state.
// +kubebuilder:validation:Enum=Schedule;Override
type DecidedBy string

const (
	// DecidedBySchedule means the schedule decided the current state.
	DecidedBySchedule DecidedBy = "Schedule"
	// DecidedByOverride means the external switch forced the current state.
	DecidedByOverride DecidedBy = "Override"
)

const (
	// ConditionReady is True when the last reconciliation applied the schedule to the target.
	ConditionReady = "Ready"

	// ConditionOverrideReachable is True when the last read of the external switch worked.
	// It is absent when no override is configured.
	ConditionOverrideReachable = "OverrideReachable"

	// OriginalReplicasAnnotation is set on a Deployment that ActiveHours scaled to zero.
	// It holds the replica count to restore when the Deployment becomes active again.
	OriginalReplicasAnnotation = "scheduling.activehours.dev/original-replicas"
)

// TargetRef names the workload that ActiveHours controls.
type TargetRef struct {
	// name of the Deployment, in the same namespace as the ActiveHours object.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// Window is one period of time during which the target should be running.
type Window struct {
	// days of the week on which this window starts.
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=7
	// +listType=set
	Days []Weekday `json:"days"`

	// start is the time the window opens, as 24-hour HH:MM in the object's timezone.
	// +required
	// +kubebuilder:validation:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]$`
	Start string `json:"start"`

	// end is the time the window closes, as 24-hour HH:MM in the object's timezone.
	// If end is the same as or earlier than start, the window closes on the following day.
	// +required
	// +kubebuilder:validation:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]$`
	End string `json:"end"`
}

// SecretKeyRef points at one value inside a Secret in the same namespace.
type SecretKeyRef struct {
	// name of the Secret.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// key inside the Secret that holds the token.
	// +optional
	// +kubebuilder:default=token
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key,omitempty"`
}

// HTTPOverride reads the switch with an HTTP GET request.
// The endpoint must answer with status 200 and a plain-text body of "on", "off" or "auto".
type HTTPOverride struct {
	// url to send the GET request to.
	// +required
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://.+`
	URL string `json:"url"`

	// authSecretRef names a Secret holding a token. When set, the request carries
	// the header "Authorization: Bearer <token>".
	// +optional
	AuthSecretRef *SecretKeyRef `json:"authSecretRef,omitempty"`
}

// Override is an external on/off switch that takes priority over the schedule.
// +kubebuilder:validation:XValidation:rule="self.type != 'http' || has(self.http)",message="http settings are required when type is http"
type Override struct {
	// type selects where the switch is read from. Each type has a settings block of the same name.
	// +required
	Type OverrideType `json:"type"`

	// pollInterval is how often the switch is read, for example "60s" or "5m". The minimum is 5s.
	// +optional
	// +kubebuilder:default="60s"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('5s')",message="pollInterval must be at least 5s"
	PollInterval *metav1.Duration `json:"pollInterval,omitempty"`

	// http holds the settings for type "http".
	// +optional
	HTTP *HTTPOverride `json:"http,omitempty"`
}

// ActiveHoursSpec defines the desired state of ActiveHours
// +kubebuilder:validation:XValidation:rule="(has(self.schedule) && size(self.schedule) > 0) || has(self.override)",message="at least one of schedule or override is required"
type ActiveHoursSpec struct {
	// targetRef is the Deployment to scale.
	// +required
	TargetRef TargetRef `json:"targetRef"`

	// timezone is the IANA timezone name used to read the schedule, for example "Asia/Kolkata".
	// +optional
	// +kubebuilder:default=UTC
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	Timezone string `json:"timezone,omitempty"`

	// schedule lists the windows during which the target should be running.
	// Outside every window the target is scaled to zero. With no windows, the
	// target runs only while the override says "on".
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	Schedule []Window `json:"schedule,omitempty"`

	// override is an optional external switch. When it says "on" or "off" it wins
	// over the schedule; when it says "auto" the schedule decides.
	// +optional
	Override *Override `json:"override,omitempty"`
}

// OverrideStatus records what the external switch last said.
type OverrideStatus struct {
	// value is the last value successfully read. It is kept when a later read fails.
	// +optional
	Value OverrideValue `json:"value,omitempty"`

	// lastCheckTime is when the switch was last read, whether or not the read worked.
	// +optional
	LastCheckTime *metav1.Time `json:"lastCheckTime,omitempty"`
}

// ActiveHoursStatus defines the observed state of ActiveHours.
type ActiveHoursStatus struct {
	// state is Active when the target should be running, and Inactive otherwise.
	// +optional
	State State `json:"state,omitempty"`

	// decidedBy says whether the schedule or the override produced the current state.
	// +optional
	DecidedBy DecidedBy `json:"decidedBy,omitempty"`

	// override records the last reading of the external switch. Absent when no override is configured.
	// +optional
	Override *OverrideStatus `json:"override,omitempty"`

	// nextTransitionTime is when the schedule will next open or close a window.
	// An override can keep the state unchanged past this time.
	// +optional
	NextTransitionTime *metav1.Time `json:"nextTransitionTime,omitempty"`

	// conditions represent the current state of the ActiveHours resource.
	// "Ready" is True when the desired state was applied to the target, and False
	// with a reason when something prevented that.
	// "OverrideReachable" is True when the last read of the external switch worked.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=".spec.targetRef.name"
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=".status.state"
// +kubebuilder:printcolumn:name="Decided By",type=string,JSONPath=".status.decidedBy"
// +kubebuilder:printcolumn:name="Override",type=string,JSONPath=".status.override.value"
// +kubebuilder:printcolumn:name="Next Change",type=string,JSONPath=".status.nextTransitionTime"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"

// ActiveHours is the Schema for the activehours API
type ActiveHours struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of ActiveHours
	// +required
	Spec ActiveHoursSpec `json:"spec"`

	// status defines the observed state of ActiveHours
	// +optional
	Status ActiveHoursStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// ActiveHoursList contains a list of ActiveHours
type ActiveHoursList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []ActiveHours `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &ActiveHours{}, &ActiveHoursList{})
		return nil
	})
}
