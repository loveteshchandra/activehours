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
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	schedulingv1alpha1 "github.com/loveteshchandra/activehours/api/v1alpha1"
)

var _ = Describe("ActiveHours Controller", func() {
	const namespace = "default"

	// 2026-11-30 is a Monday. The schedule below is Mon-Fri 09:00-19:00 UTC.
	var (
		duringHours = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
		afterHours  = time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC)
		nextOpening = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	)

	ctx := context.Background()

	newDeployment := func(name string, replicas int32) *appsv1.Deployment {
		labels := map[string]string{"app": name}
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "app", Image: "nginx"}},
					},
				},
			},
		}
	}

	newActiveHours := func(name string) *schedulingv1alpha1.ActiveHours {
		return &schedulingv1alpha1.ActiveHours{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: schedulingv1alpha1.ActiveHoursSpec{
				TargetRef: schedulingv1alpha1.TargetRef{Name: name},
				Timezone:  "UTC",
				Schedule: []schedulingv1alpha1.Window{{
					Days:  []schedulingv1alpha1.Weekday{"Mon", "Tue", "Wed", "Thu", "Fri"},
					Start: "09:00",
					End:   "19:00",
				}},
			},
		}
	}

	// create adds objects to the test cluster and removes them when the test ends.
	create := func(objs ...client.Object) {
		for _, obj := range objs {
			Expect(k8sClient.Create(ctx, obj)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
			})
		}
	}

	// reconcileAt runs the controller once, pretending the time is now.
	reconcileAt := func(name string, now time.Time) reconcile.Result {
		r := &ActiveHoursReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Now:    func() time.Time { return now },
		}
		result, err := r.Reconcile(ctx, reconcile.Request{
			NamespacedName: client.ObjectKey{Namespace: namespace, Name: name},
		})
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	getDeployment := func(name string) *appsv1.Deployment {
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, d)).To(Succeed())
		return d
	}

	getActiveHours := func(name string) *schedulingv1alpha1.ActiveHours {
		a := &schedulingv1alpha1.ActiveHours{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, a)).To(Succeed())
		return a
	}

	It("scales the Deployment to zero outside the schedule and remembers the replica count", func() {
		create(newDeployment("scale-down", 3), newActiveHours("scale-down"))

		result := reconcileAt("scale-down", afterHours)

		d := getDeployment("scale-down")
		Expect(*d.Spec.Replicas).To(Equal(int32(0)))
		Expect(d.Annotations).To(HaveKeyWithValue(schedulingv1alpha1.OriginalReplicasAnnotation, "3"))

		a := getActiveHours("scale-down")
		Expect(a.Status.State).To(Equal(schedulingv1alpha1.StateInactive))
		Expect(a.Status.NextTransitionTime.Time).To(BeTemporally("==", nextOpening))
		Expect(meta.IsStatusConditionTrue(a.Status.Conditions, schedulingv1alpha1.ConditionReady)).To(BeTrue())

		By("asking to run again when the next window opens")
		Expect(result.RequeueAfter).To(Equal(nextOpening.Sub(afterHours)))
	})

	It("restores the replica count when the schedule becomes active again", func() {
		create(newDeployment("restore", 3), newActiveHours("restore"))

		reconcileAt("restore", afterHours)
		Expect(*getDeployment("restore").Spec.Replicas).To(Equal(int32(0)))

		reconcileAt("restore", duringHours)

		d := getDeployment("restore")
		Expect(*d.Spec.Replicas).To(Equal(int32(3)))
		Expect(d.Annotations).NotTo(HaveKey(schedulingv1alpha1.OriginalReplicasAnnotation))
		Expect(getActiveHours("restore").Status.State).To(Equal(schedulingv1alpha1.StateActive))
	})

	It("leaves a running Deployment alone inside the schedule", func() {
		create(newDeployment("untouched", 2), newActiveHours("untouched"))

		reconcileAt("untouched", duringHours)

		d := getDeployment("untouched")
		Expect(*d.Spec.Replicas).To(Equal(int32(2)))
		Expect(d.Annotations).NotTo(HaveKey(schedulingv1alpha1.OriginalReplicasAnnotation))
	})

	It("does not scale up a Deployment that it did not scale down", func() {
		create(newDeployment("manual-zero", 0), newActiveHours("manual-zero"))

		reconcileAt("manual-zero", duringHours)

		Expect(*getDeployment("manual-zero").Spec.Replicas).To(Equal(int32(0)))
	})

	It("scales down again if someone scales up outside the schedule", func() {
		create(newDeployment("manual-up", 3), newActiveHours("manual-up"))
		reconcileAt("manual-up", afterHours)

		d := getDeployment("manual-up")
		d.Spec.Replicas = new(int32(5))
		Expect(k8sClient.Update(ctx, d)).To(Succeed())

		reconcileAt("manual-up", afterHours)

		d = getDeployment("manual-up")
		Expect(*d.Spec.Replicas).To(Equal(int32(0)))
		Expect(d.Annotations).To(HaveKeyWithValue(schedulingv1alpha1.OriginalReplicasAnnotation, "5"))
	})

	It("reports a missing Deployment in the status", func() {
		create(newActiveHours("no-target"))

		reconcileAt("no-target", duringHours)

		cond := meta.FindStatusCondition(getActiveHours("no-target").Status.Conditions, schedulingv1alpha1.ConditionReady)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonTargetNotFound))
	})

	It("reports an unknown timezone in the status", func() {
		a := newActiveHours("bad-timezone")
		a.Spec.Timezone = "Mars/Olympus"
		create(newDeployment("bad-timezone", 3), a)

		reconcileAt("bad-timezone", afterHours)

		cond := meta.FindStatusCondition(getActiveHours("bad-timezone").Status.Conditions, schedulingv1alpha1.ConditionReady)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Reason).To(Equal(reasonInvalidSchedule))
		By("not touching the Deployment")
		Expect(*getDeployment("bad-timezone").Spec.Replicas).To(Equal(int32(3)))
	})

	It("does nothing when the ActiveHours object does not exist", func() {
		Expect(reconcileAt("does-not-exist", duringHours)).To(Equal(reconcile.Result{}))
	})

	Context("with an HTTP override", func() {
		// fakeSwitch is a throwaway HTTP endpoint whose answer the test controls.
		type fakeSwitch struct {
			mu     sync.Mutex
			status int
			body   string
			hits   int
			auth   string
			url    string
		}
		set := func(f *fakeSwitch, status int, body string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.status, f.body = status, body
		}
		hits := func(f *fakeSwitch) int {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.hits
		}
		newSwitch := func(body string) *fakeSwitch {
			f := &fakeSwitch{status: http.StatusOK, body: body}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.hits++
				f.auth = r.Header.Get("Authorization")
				w.WriteHeader(f.status)
				_, _ = w.Write([]byte(f.body))
			}))
			DeferCleanup(srv.Close)
			f.url = srv.URL
			return f
		}

		withOverride := func(name, url string) *schedulingv1alpha1.ActiveHours {
			a := newActiveHours(name)
			a.Spec.Override = &schedulingv1alpha1.Override{
				Type: schedulingv1alpha1.OverrideTypeHTTP,
				HTTP: &schedulingv1alpha1.HTTPOverride{URL: url},
			}
			return a
		}

		reachable := func(name string) *metav1.Condition {
			return meta.FindStatusCondition(
				getActiveHours(name).Status.Conditions, schedulingv1alpha1.ConditionOverrideReachable)
		}

		It("forces the Deployment off inside the schedule when the switch says off", func() {
			sw := newSwitch("off")
			create(newDeployment("force-off", 3), withOverride("force-off", sw.url))

			reconcileAt("force-off", duringHours)

			Expect(*getDeployment("force-off").Spec.Replicas).To(Equal(int32(0)))
			a := getActiveHours("force-off")
			Expect(a.Status.State).To(Equal(schedulingv1alpha1.StateInactive))
			Expect(a.Status.DecidedBy).To(Equal(schedulingv1alpha1.DecidedByOverride))
			Expect(a.Status.Override.Value).To(Equal(schedulingv1alpha1.OverrideOff))
			Expect(reachable("force-off").Status).To(Equal(metav1.ConditionTrue))
		})

		It("keeps the Deployment running outside the schedule when the switch says on", func() {
			sw := newSwitch("on")
			create(newDeployment("force-on", 3), withOverride("force-on", sw.url))

			reconcileAt("force-on", afterHours)

			Expect(*getDeployment("force-on").Spec.Replicas).To(Equal(int32(3)))
			a := getActiveHours("force-on")
			Expect(a.Status.State).To(Equal(schedulingv1alpha1.StateActive))
			Expect(a.Status.DecidedBy).To(Equal(schedulingv1alpha1.DecidedByOverride))
		})

		It("follows the schedule when the switch says auto", func() {
			sw := newSwitch("auto")
			create(newDeployment("auto", 3), withOverride("auto", sw.url))

			reconcileAt("auto", afterHours)

			Expect(*getDeployment("auto").Spec.Replicas).To(Equal(int32(0)))
			a := getActiveHours("auto")
			Expect(a.Status.DecidedBy).To(Equal(schedulingv1alpha1.DecidedBySchedule))
			Expect(a.Status.Override.Value).To(Equal(schedulingv1alpha1.OverrideAuto))
		})

		It("brings the Deployment back when the switch goes from off to on", func() {
			sw := newSwitch("off")
			create(newDeployment("flip", 3), withOverride("flip", sw.url))
			reconcileAt("flip", afterHours)
			Expect(*getDeployment("flip").Spec.Replicas).To(Equal(int32(0)))

			set(sw, http.StatusOK, "on")
			reconcileAt("flip", afterHours.Add(2*time.Minute))

			Expect(*getDeployment("flip").Spec.Replicas).To(Equal(int32(3)))
		})

		It("keeps the last known value when the switch stops answering", func() {
			sw := newSwitch("on")
			create(newDeployment("blip", 3), withOverride("blip", sw.url))
			reconcileAt("blip", afterHours)
			Expect(*getDeployment("blip").Spec.Replicas).To(Equal(int32(3)))

			set(sw, http.StatusInternalServerError, "")
			reconcileAt("blip", afterHours.Add(2*time.Minute))

			By("still running, because the last good answer was on")
			Expect(*getDeployment("blip").Spec.Replicas).To(Equal(int32(3)))
			a := getActiveHours("blip")
			Expect(a.Status.Override.Value).To(Equal(schedulingv1alpha1.OverrideOn))
			cond := reachable("blip")
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(reasonFetchFailed))
			By("still reporting Ready, because the desired state was applied")
			Expect(meta.IsStatusConditionTrue(a.Status.Conditions, schedulingv1alpha1.ConditionReady)).To(BeTrue())
		})

		It("falls back to the schedule when the switch has never answered", func() {
			sw := newSwitch("")
			set(sw, http.StatusInternalServerError, "")
			create(newDeployment("never", 3), withOverride("never", sw.url))

			reconcileAt("never", afterHours)

			Expect(*getDeployment("never").Spec.Replicas).To(Equal(int32(0)))
			Expect(getActiveHours("never").Status.DecidedBy).To(Equal(schedulingv1alpha1.DecidedBySchedule))
			Expect(reachable("never").Status).To(Equal(metav1.ConditionFalse))
		})

		It("only contacts the switch once per poll interval", func() {
			sw := newSwitch("auto")
			create(newDeployment("poll", 3), withOverride("poll", sw.url))

			result := reconcileAt("poll", duringHours)
			Expect(hits(sw)).To(Equal(1))
			By("asking to run again after the default 60s interval")
			Expect(result.RequeueAfter).To(Equal(60 * time.Second))

			result = reconcileAt("poll", duringHours.Add(20*time.Second))
			Expect(hits(sw)).To(Equal(1), "a reconcile before the interval has passed must reuse the saved value")
			Expect(result.RequeueAfter).To(Equal(40 * time.Second))

			reconcileAt("poll", duringHours.Add(60*time.Second))
			Expect(hits(sw)).To(Equal(2))
		})

		It("reads the switch again straight away when the object is edited", func() {
			sw := newSwitch("auto")
			create(newDeployment("edited", 3), withOverride("edited", sw.url))
			reconcileAt("edited", duringHours)
			Expect(hits(sw)).To(Equal(1))

			a := getActiveHours("edited")
			a.Spec.Timezone = "Asia/Kolkata"
			Expect(k8sClient.Update(ctx, a)).To(Succeed())

			reconcileAt("edited", duringHours.Add(time.Second))
			Expect(hits(sw)).To(Equal(2))
		})

		It("comes back at the schedule boundary when that is sooner than the next poll", func() {
			sw := newSwitch("auto")
			create(newDeployment("boundary", 3), withOverride("boundary", sw.url))

			closing := time.Date(2026, 11, 30, 19, 0, 0, 0, time.UTC)
			result := reconcileAt("boundary", closing.Add(-10*time.Second))

			Expect(result.RequeueAfter).To(Equal(10 * time.Second))
		})

		It("sends the token from the referenced Secret", func() {
			sw := newSwitch("on")
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "switch-token", Namespace: namespace},
				StringData: map[string]string{"token": "s3cret"},
			}
			a := withOverride("with-token", sw.url)
			a.Spec.Override.HTTP.AuthSecretRef = &schedulingv1alpha1.SecretKeyRef{Name: "switch-token"}
			create(secret, newDeployment("with-token", 3), a)

			reconcileAt("with-token", afterHours)

			sw.mu.Lock()
			defer sw.mu.Unlock()
			Expect(sw.auth).To(Equal("Bearer s3cret"))
		})

		It("does not contact the switch when the referenced Secret is missing", func() {
			sw := newSwitch("on")
			a := withOverride("no-secret", sw.url)
			a.Spec.Override.HTTP.AuthSecretRef = &schedulingv1alpha1.SecretKeyRef{Name: "missing"}
			create(newDeployment("no-secret", 3), a)

			reconcileAt("no-secret", duringHours)

			Expect(hits(sw)).To(Equal(0))
			cond := reachable("no-secret")
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Message).To(ContainSubstring("not found"))
		})

		It("works with an override and no schedule at all", func() {
			sw := newSwitch("on")
			a := withOverride("switch-only", sw.url)
			a.Spec.Schedule = nil
			create(newDeployment("switch-only", 3), a)

			reconcileAt("switch-only", afterHours)
			Expect(*getDeployment("switch-only").Spec.Replicas).To(Equal(int32(3)))

			set(sw, http.StatusOK, "off")
			reconcileAt("switch-only", afterHours.Add(2*time.Minute))
			Expect(*getDeployment("switch-only").Spec.Replicas).To(Equal(int32(0)))
		})

		It("clears the override status when the override is removed", func() {
			sw := newSwitch("on")
			create(newDeployment("removed", 3), withOverride("removed", sw.url))
			reconcileAt("removed", afterHours)

			a := getActiveHours("removed")
			a.Spec.Override = nil
			Expect(k8sClient.Update(ctx, a)).To(Succeed())
			reconcileAt("removed", afterHours)

			a = getActiveHours("removed")
			Expect(a.Status.Override).To(BeNil())
			Expect(reachable("removed")).To(BeNil())
			By("following the schedule again")
			Expect(*getDeployment("removed").Spec.Replicas).To(Equal(int32(0)))
		})

		It("rejects type http without http settings", func() {
			a := withOverride("no-http-block", "http://example.invalid")
			a.Spec.Override.HTTP = nil
			Expect(k8sClient.Create(ctx, a)).NotTo(Succeed())
		})

		It("rejects a URL that is not http or https", func() {
			Expect(k8sClient.Create(ctx, withOverride("bad-url", "ftp://example.invalid"))).NotTo(Succeed())
		})

		It("rejects a poll interval under 5 seconds", func() {
			a := withOverride("fast-poll", "http://example.invalid")
			a.Spec.Override.PollInterval = &metav1.Duration{Duration: time.Second}
			Expect(k8sClient.Create(ctx, a)).NotTo(Succeed())
		})

		It("accepts a custom poll interval and defaults it to 60s", func() {
			a := withOverride("custom-poll", "http://example.invalid")
			a.Spec.Override.PollInterval = &metav1.Duration{Duration: 5 * time.Minute}
			create(a, withOverride("default-poll", "http://example.invalid"))

			Expect(getActiveHours("custom-poll").Spec.Override.PollInterval.Duration).To(Equal(5 * time.Minute))
			Expect(getActiveHours("default-poll").Spec.Override.PollInterval.Duration).To(Equal(60 * time.Second))
		})
	})

	Context("input validation by the API server", func() {
		It("rejects a time that is not HH:MM", func() {
			a := newActiveHours("bad-time")
			a.Spec.Schedule[0].Start = "9am"
			Expect(k8sClient.Create(ctx, a)).NotTo(Succeed())
		})

		It("rejects an unknown day", func() {
			a := newActiveHours("bad-day")
			a.Spec.Schedule[0].Days = []schedulingv1alpha1.Weekday{"Funday"}
			Expect(k8sClient.Create(ctx, a)).NotTo(Succeed())
		})

		It("rejects an object with neither a schedule nor an override", func() {
			a := newActiveHours("no-schedule")
			a.Spec.Schedule = nil
			Expect(k8sClient.Create(ctx, a)).NotTo(Succeed())
		})

		It("defaults the timezone to UTC", func() {
			a := newActiveHours("default-timezone")
			a.Spec.Timezone = ""
			create(a)
			Expect(getActiveHours("default-timezone").Spec.Timezone).To(Equal("UTC"))
		})
	})
})
