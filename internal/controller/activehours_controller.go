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

package controller

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	schedulingv1alpha1 "github.com/loveteshchandra/activehours/api/v1alpha1"
	"github.com/loveteshchandra/activehours/internal/schedule"
	"github.com/loveteshchandra/activehours/internal/source"
)

// Reasons reported on the Ready condition.
const (
	reasonScheduleApplied = "ScheduleApplied"
	reasonInvalidSchedule = "InvalidSchedule"
	reasonTargetNotFound  = "TargetNotFound"
)

// Reasons reported on the OverrideReachable condition.
const (
	reasonFetchSucceeded = "FetchSucceeded"
	reasonFetchFailed    = "FetchFailed"
)

// defaultPollInterval is used when the object does not set one.
const defaultPollInterval = 60 * time.Second

// ActiveHoursReconciler reconciles a ActiveHours object
type ActiveHoursReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Now returns the current time. Tests replace it to pretend it is some
	// other time; when left unset the real clock is used.
	Now func() time.Time

	// SecretReader reads Secrets straight from the API server, one at a time.
	// Using it means the operator only needs permission to "get" a Secret,
	// not to list and watch every Secret in the cluster. When left unset,
	// Client is used.
	SecretReader client.Reader
}

// +kubebuilder:rbac:groups=scheduling.activehours.dev,resources=activehours,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=scheduling.activehours.dev,resources=activehours/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=scheduling.activehours.dev,resources=activehours/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

// Reconcile makes the target Deployment match the desired state right now.
//
// The desired state comes from two inputs. The schedule says "running inside
// a window, zero outside". The optional override (an external switch) wins
// over the schedule when it says "on" or "off", and steps aside when it says
// "auto".
//
// It runs when an ActiveHours object changes, when a Deployment in the same
// namespace changes, at each schedule boundary, and at each poll of the
// override. It is safe to run any
// number of times: if nothing needs changing, nothing is changed.
func (r *ActiveHoursReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	activeHours := &schedulingv1alpha1.ActiveHours{}
	if err := r.Get(ctx, req.NamespacedName, activeHours); err != nil {
		// The object was deleted: nothing to do.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	previousStatus := activeHours.Status.DeepCopy()

	// 1. Ask the schedule whether the target should be running now.
	now := r.now()
	active, next, err := schedule.Evaluate(activeHours.Spec.Schedule, activeHours.Spec.Timezone, now)
	if err != nil {
		// The spec is wrong (for example an unknown timezone). Retrying will not
		// help; we report it and wait for the user to fix the object.
		// This is the user's mistake, not a failure of ours, so it is logged as
		// information rather than as an error with a stack trace.
		log.Info("Could not evaluate schedule", "reason", err.Error())
		activeHours.Status.State = ""
		activeHours.Status.DecidedBy = ""
		activeHours.Status.NextTransitionTime = nil
		setReady(activeHours, metav1.ConditionFalse, reasonInvalidSchedule, err.Error())
		return ctrl.Result{}, r.updateStatus(ctx, activeHours, previousStatus)
	}

	activeHours.Status.DecidedBy = schedulingv1alpha1.DecidedBySchedule
	activeHours.Status.NextTransitionTime = nil
	result := ctrl.Result{}
	if !next.IsZero() {
		activeHours.Status.NextTransitionTime = &metav1.Time{Time: next}
		// Come back exactly when the schedule next flips.
		result.RequeueAfter = next.Sub(now)
	}

	// 2. Ask the override, if there is one. "on" and "off" beat the schedule.
	if activeHours.Spec.Override != nil {
		value, nextPoll := r.readOverride(ctx, activeHours, now)
		switch value {
		case schedulingv1alpha1.OverrideOn:
			active = true
			activeHours.Status.DecidedBy = schedulingv1alpha1.DecidedByOverride
		case schedulingv1alpha1.OverrideOff:
			active = false
			activeHours.Status.DecidedBy = schedulingv1alpha1.DecidedByOverride
		}
		// Come back for the next poll, unless the schedule flips sooner.
		if result.RequeueAfter == 0 || nextPoll < result.RequeueAfter {
			result.RequeueAfter = nextPoll
		}
	} else {
		activeHours.Status.Override = nil
		meta.RemoveStatusCondition(&activeHours.Status.Conditions, schedulingv1alpha1.ConditionOverrideReachable)
	}

	activeHours.Status.State = schedulingv1alpha1.StateInactive
	if active {
		activeHours.Status.State = schedulingv1alpha1.StateActive
	}

	// 3. Find the Deployment.
	deployment := &appsv1.Deployment{}
	key := types.NamespacedName{Namespace: activeHours.Namespace, Name: activeHours.Spec.TargetRef.Name}
	if err := r.Get(ctx, key, deployment); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		// We watch Deployments, so we will run again as soon as it is created.
		log.Info("Could not find target Deployment", "deployment", key.Name)
		setReady(activeHours, metav1.ConditionFalse, reasonTargetNotFound,
			fmt.Sprintf("Deployment %q not found", key.Name))
		return result, r.updateStatus(ctx, activeHours, previousStatus)
	}

	// 4. Scale it if needed.
	if err := r.scale(ctx, deployment, active); err != nil {
		return ctrl.Result{}, err
	}

	// 5. Record the outcome.
	setReady(activeHours, metav1.ConditionTrue, reasonScheduleApplied,
		fmt.Sprintf("Deployment %q is in the desired state", key.Name))
	return result, r.updateStatus(ctx, activeHours, previousStatus)
}

// readOverride returns what the external switch says, and how long to wait
// before reading it again.
//
// The switch is only contacted when a poll is due; in between, the value saved
// in the object's status is reused. If a read fails, the last value that was
// read successfully stays in force, so a network blip never flips an
// application on or off. If no read has ever worked, the answer is "auto",
// which leaves the decision to the schedule.
func (r *ActiveHoursReconciler) readOverride(
	ctx context.Context, activeHours *schedulingv1alpha1.ActiveHours, now time.Time,
) (schedulingv1alpha1.OverrideValue, time.Duration) {
	log := logf.FromContext(ctx)

	interval := defaultPollInterval
	if p := activeHours.Spec.Override.PollInterval; p != nil && p.Duration > 0 {
		interval = p.Duration
	}
	if activeHours.Status.Override == nil {
		activeHours.Status.Override = &schedulingv1alpha1.OverrideStatus{}
	}
	status := activeHours.Status.Override

	// A poll is due if we have never read the switch, if the object was edited
	// since the last read (the URL may have changed), or if the interval has passed.
	condition := meta.FindStatusCondition(activeHours.Status.Conditions, schedulingv1alpha1.ConditionOverrideReachable)
	due := status.LastCheckTime == nil ||
		condition == nil ||
		condition.ObservedGeneration != activeHours.Generation ||
		!now.Before(status.LastCheckTime.Add(interval))

	if due {
		value, err := r.fetchOverride(ctx, activeHours)
		status.LastCheckTime = &metav1.Time{Time: now}
		if err != nil {
			log.Info("Could not read override, keeping last known value",
				"reason", err.Error(), "lastKnownValue", status.Value)
			setCondition(activeHours, schedulingv1alpha1.ConditionOverrideReachable,
				metav1.ConditionFalse, reasonFetchFailed, err.Error())
		} else {
			if value != status.Value {
				log.Info("Override changed", "from", status.Value, "to", value)
			}
			status.Value = value
			setCondition(activeHours, schedulingv1alpha1.ConditionOverrideReachable,
				metav1.ConditionTrue, reasonFetchSucceeded, "Override was read successfully")
		}
	}

	nextPoll := status.LastCheckTime.Add(interval).Sub(now)
	if nextPoll <= 0 {
		nextPoll = interval
	}
	if status.Value == "" {
		return schedulingv1alpha1.OverrideAuto, nextPoll
	}
	return status.Value, nextPoll
}

// fetchOverride contacts the external switch once.
func (r *ActiveHoursReconciler) fetchOverride(
	ctx context.Context, activeHours *schedulingv1alpha1.ActiveHours,
) (schedulingv1alpha1.OverrideValue, error) {
	src, err := r.buildSource(ctx, activeHours)
	if err != nil {
		return "", err
	}
	value, err := src.Fetch(ctx)
	if err != nil {
		return "", err
	}
	return schedulingv1alpha1.OverrideValue(value), nil
}

// buildSource creates the right kind of source for the object's override type.
// This is the one place to extend when a new type of switch is added.
func (r *ActiveHoursReconciler) buildSource(
	ctx context.Context, activeHours *schedulingv1alpha1.ActiveHours,
) (source.Source, error) {
	override := activeHours.Spec.Override
	switch override.Type {
	case schedulingv1alpha1.OverrideTypeHTTP:
		if override.HTTP == nil {
			return nil, fmt.Errorf("override type %q needs an http settings block", override.Type)
		}
		token, err := r.readToken(ctx, activeHours.Namespace, override.HTTP.AuthSecretRef)
		if err != nil {
			return nil, err
		}
		return &source.HTTP{URL: override.HTTP.URL, Token: token}, nil
	default:
		return nil, fmt.Errorf("unsupported override type %q", override.Type)
	}
}

// readToken returns the token stored in the referenced Secret, or "" when no
// Secret is referenced.
func (r *ActiveHoursReconciler) readToken(
	ctx context.Context, namespace string, ref *schedulingv1alpha1.SecretKeyRef,
) (string, error) {
	if ref == nil {
		return "", nil
	}
	reader := r.SecretReader
	if reader == nil {
		reader = r.Client
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("auth Secret %q not found", ref.Name)
		}
		return "", fmt.Errorf("could not read auth Secret %q: %w", ref.Name, err)
	}
	key := ref.Key
	if key == "" {
		key = "token"
	}
	token := strings.TrimSpace(string(secret.Data[key]))
	if token == "" {
		return "", fmt.Errorf("auth Secret %q has no value under key %q", ref.Name, key)
	}
	return token, nil
}

// scale brings the Deployment in line with the desired state.
//
// Going inactive: remember the current replica count in an annotation, then
// scale to zero.
// Going active: restore the remembered count. A Deployment at zero without the
// annotation was not scaled down by us, so it is left alone.
func (r *ActiveHoursReconciler) scale(ctx context.Context, deployment *appsv1.Deployment, active bool) error {
	log := logf.FromContext(ctx)

	// Kubernetes treats a missing replica count as 1.
	current := int32(1)
	if deployment.Spec.Replicas != nil {
		current = *deployment.Spec.Replicas
	}
	saved, hasSaved := deployment.Annotations[schedulingv1alpha1.OriginalReplicasAnnotation]

	before := deployment.DeepCopy()
	switch {
	case !active && current > 0:
		if deployment.Annotations == nil {
			deployment.Annotations = map[string]string{}
		}
		deployment.Annotations[schedulingv1alpha1.OriginalReplicasAnnotation] = strconv.Itoa(int(current))
		deployment.Spec.Replicas = new(int32(0))
		log.Info("Scaling Deployment to zero", "deployment", deployment.Name, "previousReplicas", current)

	case active && current == 0 && hasSaved:
		restore := int32(1)
		if n, err := strconv.ParseInt(saved, 10, 32); err == nil && n > 0 {
			restore = int32(n)
		} else {
			log.Info("Ignored unreadable saved replica count, restoring to 1",
				"deployment", deployment.Name, "saved", saved)
		}
		delete(deployment.Annotations, schedulingv1alpha1.OriginalReplicasAnnotation)
		deployment.Spec.Replicas = &restore
		log.Info("Restoring Deployment replicas", "deployment", deployment.Name, "replicas", restore)

	case active && current > 0 && hasSaved:
		// Someone scaled it back up themselves; the saved count is out of date.
		delete(deployment.Annotations, schedulingv1alpha1.OriginalReplicasAnnotation)

	default:
		return nil // already as it should be
	}

	// Patch sends only the fields we changed, so we do not overwrite anyone else's edits.
	return r.Patch(ctx, deployment, client.MergeFrom(before))
}

// updateStatus saves the status, but only if it actually changed.
func (r *ActiveHoursReconciler) updateStatus(
	ctx context.Context, activeHours *schedulingv1alpha1.ActiveHours, previous *schedulingv1alpha1.ActiveHoursStatus,
) error {
	if equality.Semantic.DeepEqual(previous, &activeHours.Status) {
		return nil
	}
	// Patch sends just the status fields that changed. A plain Update would be
	// refused whenever our copy of the object is a moment out of date, which
	// happens routinely right after we scale the Deployment.
	base := activeHours.DeepCopy()
	base.Status = *previous
	return r.Status().Patch(ctx, activeHours, client.MergeFrom(base))
}

// setReady records the Ready condition on the object (in memory only).
func setReady(activeHours *schedulingv1alpha1.ActiveHours, status metav1.ConditionStatus, reason, message string) {
	setCondition(activeHours, schedulingv1alpha1.ConditionReady, status, reason, message)
}

// setCondition records a condition on the object (in memory only).
func setCondition(
	activeHours *schedulingv1alpha1.ActiveHours,
	conditionType string, status metav1.ConditionStatus, reason, message string,
) {
	meta.SetStatusCondition(&activeHours.Status.Conditions, metav1.Condition{
		Type:               conditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: activeHours.Generation,
	})
}

func (r *ActiveHoursReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// activeHoursForDeployment finds the ActiveHours objects that target a given
// Deployment, so a change to the Deployment triggers their reconciliation.
func (r *ActiveHoursReconciler) activeHoursForDeployment(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &schedulingv1alpha1.ActiveHoursList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		logf.FromContext(ctx).Error(err, "Could not list ActiveHours", "namespace", obj.GetNamespace())
		return nil
	}
	var requests []reconcile.Request
	for i := range list.Items {
		if list.Items[i].Spec.TargetRef.Name == obj.GetName() {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
	}
	return requests
}

// SetupWithManager sets up the controller with the Manager.
func (r *ActiveHoursReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&schedulingv1alpha1.ActiveHours{}).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(r.activeHoursForDeployment)).
		Named("activehours").
		Complete(r)
}
