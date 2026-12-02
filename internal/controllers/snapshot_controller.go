// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/render"
)

// DevPodSnapshotReconciler reconciles DevPodSnapshot objects.
type DevPodSnapshotReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// SnapshotImage is the Job image (images/snapshot); DockerImage, if
	// set, replaces it on Docker nodes.
	SnapshotImage string
	DockerImage   string
	// ContainerdSocket on the nodes; "" = the default path.
	ContainerdSocket string
	// PlainHTTPRegistries are the registries snapshot Jobs push to without TLS.
	PlainHTTPRegistries []string
	// PullSecrets are the cluster's image pull Secrets, on every Job.
	PullSecrets []string
	// MaxPerUser: the succeeded saves a user keeps — once one succeeds,
	// the oldest past it go (their records; the images stay). 0: all.
	MaxPerUser int
}

// +kubebuilder:rbac:groups=devpod.io,resources=devpodsnapshots,verbs=get;list;watch;update;patch;delete
// +kubebuilder:rbac:groups=devpod.io,resources=devpodsnapshots/status,verbs=patch
// +kubebuilder:rbac:groups=devpod.io,resources=devpods,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;create;update
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;patch;delete

func (r *DevPodSnapshotReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx).WithValues("snapshot", req.NamespacedName)
	_ = log

	var snap devpodv1alpha1.DevPodSnapshot
	if err := r.Get(ctx, req.NamespacedName, &snap); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get snapshot: %w", err)
	}

	if snap.Status.Phase == devpodv1alpha1.SnapshotSucceeded ||
		snap.Status.Phase == devpodv1alpha1.SnapshotFailed {
		return ctrl.Result{}, nil
	}

	// Convert inline pushAuth to a dockerconfigjson Secret, then clear
	// the plaintext from the spec. This is an atomic read-modify-write:
	// the controller creates the Secret, patches the CR to swap
	// pushAuth → pushSecretRef, and requeues.
	if snap.Spec.PushAuth != nil {
		why, err := r.materializePushAuth(ctx, &snap)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("materialize push auth: %w", err)
		}
		if why != "" {
			return ctrl.Result{}, r.setFailed(ctx, &snap, "%s", why)
		}
		return ctrl.Result{Requeue: true}, nil
	}

	if snap.Status.JobRef != nil {
		return r.reconcileExistingJob(ctx, &snap)
	}

	var dp devpodv1alpha1.DevPod
	dpKey := types.NamespacedName{Name: snap.Spec.DevPodName, Namespace: snap.Namespace}
	if err := r.Get(ctx, dpKey, &dp); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.setFailed(ctx, &snap, "DevPod %q not found", snap.Spec.DevPodName)
		}
		return ctrl.Result{}, fmt.Errorf("get devpod: %w", err)
	}
	if dp.Status.Phase != devpodv1alpha1.DevPodRunning {
		return ctrl.Result{}, r.setFailed(ctx, &snap, "DevPod %q is not running (phase: %s)", snap.Spec.DevPodName, dp.Status.Phase)
	}

	var pod corev1.Pod
	podKey := types.NamespacedName{Name: render.PodName(&dp), Namespace: snap.Namespace}
	if err := r.Get(ctx, podKey, &pod); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.setFailed(ctx, &snap, "Pod %q not found", podKey.Name)
		}
		return ctrl.Result{}, fmt.Errorf("get pod: %w", err)
	}
	if pod.Status.Phase != corev1.PodRunning {
		return ctrl.Result{}, r.setFailed(ctx, &snap, "Pod %q is not running (phase: %s)", pod.Name, pod.Status.Phase)
	}

	rawID, err := extractContainerID(pod.Status.ContainerStatuses, pod.Spec.Containers[0].Name)
	if err != nil {
		return ctrl.Result{}, r.setFailed(ctx, &snap, "container ID: %v", err)
	}
	containerRuntime, containerID, err := render.SplitContainerID(rawID)
	if err != nil {
		return ctrl.Result{}, r.setFailed(ctx, &snap, "%v", err)
	}

	nodeName := pod.Spec.NodeName
	if nodeName == "" {
		return ctrl.Result{}, r.setFailed(ctx, &snap, "Pod %q has no nodeName", pod.Name)
	}

	var pushSecret *string
	if snap.Spec.PushSecretRef != nil {
		why, err := r.notItsPushSecret(ctx, &snap, dp.Spec.Owner, snap.Spec.PushSecretRef.Name)
		if err != nil {
			return ctrl.Result{}, err
		}
		if why != "" {
			return ctrl.Result{}, r.setFailed(ctx, &snap, "%s", why)
		}
		pushSecret = &snap.Spec.PushSecretRef.Name
	}
	image := r.SnapshotImage
	if containerRuntime == render.RuntimeDocker && r.DockerImage != "" {
		image = r.DockerImage
	}
	job := render.SnapshotJob(&snap, render.SnapshotTarget{
		Runtime: containerRuntime, ContainerID: containerID, NodeName: nodeName,
		PushSecret: pushSecret, Image: image, ContainerdSocket: r.ContainerdSocket,
		PlainHTTPRegistries: r.PlainHTTPRegistries, PullSecrets: r.PullSecrets,
	})

	if err := controllerutil.SetControllerReference(&snap, job, r.Scheme); err != nil {
		return ctrl.Result{}, fmt.Errorf("set ownerref on job: %w", err)
	}
	if err := r.Create(ctx, job); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, fmt.Errorf("create snapshot job: %w", err)
		}
		// made before, its status not written (a conflict): take it up —
		// not made again and again, nor pushed twice once it is gone
		var there batchv1.Job
		if err := r.Get(ctx, client.ObjectKeyFromObject(job), &there); err != nil {
			return ctrl.Result{}, fmt.Errorf("get snapshot job: %w", err)
		}
		if !metav1.IsControlledBy(&there, &snap) {
			return ctrl.Result{}, r.setFailed(ctx, &snap, "Job %q is there and is not this snapshot's", job.Name)
		}
	}

	return ctrl.Result{}, r.setRunning(ctx, &snap, job.Name)
}

func (r *DevPodSnapshotReconciler) reconcileExistingJob(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot) (ctrl.Result, error) {
	var job batchv1.Job
	jobKey := types.NamespacedName{Name: snap.Status.JobRef.Name, Namespace: snap.Namespace}
	if err := r.Get(ctx, jobKey, &job); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.setFailed(ctx, snap, "snapshot Job %q disappeared", jobKey.Name)
		}
		return ctrl.Result{}, fmt.Errorf("get snapshot job: %w", err)
	}

	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobComplete && c.Status == corev1.ConditionTrue {
			return ctrl.Result{}, r.setSucceeded(ctx, snap, r.jobResult(ctx, &job))
		}
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			// the script's own reason beats the Job's generic one
			if res := r.jobResult(ctx, &job); res.Error != "" {
				return ctrl.Result{}, r.setFailed(ctx, snap, "%s", res.Error)
			}
			return ctrl.Result{}, r.setFailed(ctx, snap, "snapshot Job failed: %s", c.Message)
		}
	}

	return ctrl.Result{}, nil
}

// jobResult reads what the Job's script reported in its termination
// message (render.ParseSnapshotResult).
func (r *DevPodSnapshotReconciler) jobResult(ctx context.Context, job *batchv1.Job) render.SnapshotResult {
	var pods corev1.PodList
	if err := r.List(ctx, &pods,
		client.InNamespace(job.Namespace),
		client.MatchingLabels{"job-name": job.Name},
	); err != nil {
		return render.SnapshotResult{}
	}
	for _, pod := range pods.Items {
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name == render.SnapshotContainer && cs.State.Terminated != nil {
				return render.ParseSnapshotResult(cs.State.Terminated.Message)
			}
		}
	}
	return render.SnapshotResult{}
}

// extractContainerID returns the named container's ID as the kubelet
// reports it, runtime prefix included ("containerd://…").
func extractContainerID(statuses []corev1.ContainerStatus, name string) (string, error) {
	for _, cs := range statuses {
		if cs.Name == name {
			if cs.ContainerID == "" {
				return "", fmt.Errorf("container %q has no containerID", name)
			}
			return cs.ContainerID, nil
		}
	}
	return "", fmt.Errorf("container %q not found in pod status", name)
}

func (r *DevPodSnapshotReconciler) setFailed(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot, format string, args ...any) error {
	patch := client.MergeFrom(snap.DeepCopy())
	snap.Status.Phase = devpodv1alpha1.SnapshotFailed
	snap.Status.Message = fmt.Sprintf(format, args...)
	now := metav1.Now()
	snap.Status.CompletedAt = &now
	apimeta.SetStatusCondition(&snap.Status.Conditions, metav1.Condition{
		Type:               "Complete",
		Status:             metav1.ConditionFalse,
		Reason:             "Failed",
		Message:            snap.Status.Message,
		LastTransitionTime: metav1.Now(),
	})
	return r.Status().Patch(ctx, snap, patch)
}

func (r *DevPodSnapshotReconciler) setRunning(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot, jobName string) error {
	patch := client.MergeFrom(snap.DeepCopy())
	snap.Status.Phase = devpodv1alpha1.SnapshotRunning
	snap.Status.JobRef = &devpodv1alpha1.JobRef{Name: jobName}
	now := metav1.Now()
	snap.Status.StartedAt = &now
	return r.Status().Patch(ctx, snap, patch)
}

func (r *DevPodSnapshotReconciler) setSucceeded(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot, res render.SnapshotResult) error {
	patch := client.MergeFrom(snap.DeepCopy())
	snap.Status.Phase = devpodv1alpha1.SnapshotSucceeded
	snap.Status.Digest = res.Digest
	snap.Status.SizeBytes = res.SizeBytes
	now := metav1.Now()
	snap.Status.CompletedAt = &now
	apimeta.SetStatusCondition(&snap.Status.Conditions, metav1.Condition{
		Type:               "Complete",
		Status:             metav1.ConditionTrue,
		Reason:             "Succeeded",
		LastTransitionTime: metav1.Now(),
	})
	if err := r.Status().Patch(ctx, snap, patch); err != nil {
		return err
	}
	if err := r.dropSuperseded(ctx, snap); err != nil {
		return err
	}
	return r.keepNewest(ctx, snap)
}

// keepNewest: of snap's owner's succeeded saves, the newest MaxPerUser
// stay and the older go — their records; the images stay in their
// registry. Failed and running ones are not counted.
func (r *DevPodSnapshotReconciler) keepNewest(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot) error {
	owner := snap.Labels[render.LabelOwner]
	if r.MaxPerUser <= 0 || owner == "" {
		return nil
	}
	var list devpodv1alpha1.DevPodSnapshotList
	if err := r.List(ctx, &list, client.InNamespace(snap.Namespace), client.MatchingLabels{render.LabelOwner: owner}); err != nil {
		return fmt.Errorf("list snapshots: %w", err)
	}
	var done []*devpodv1alpha1.DevPodSnapshot
	for i := range list.Items {
		if o := &list.Items[i]; o.Status.Phase == devpodv1alpha1.SnapshotSucceeded && o.DeletionTimestamp.IsZero() {
			done = append(done, o)
		}
	}
	when := func(o *devpodv1alpha1.DevPodSnapshot) time.Time {
		if o.Status.CompletedAt != nil {
			return o.Status.CompletedAt.Time
		}
		return o.CreationTimestamp.Time
	}
	sort.Slice(done, func(i, j int) bool { return when(done[i]).After(when(done[j])) })
	for _, o := range done[min(len(done), r.MaxPerUser):] {
		if err := r.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete an older snapshot %s: %w", o.Name, err)
		}
	}
	return nil
}

// dropSuperseded removes the older finished snapshots of the same image
// address and owner: the tag now points at this one, so they describe an
// image the address no longer has. Running ones are left alone.
func (r *DevPodSnapshotReconciler) dropSuperseded(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot) error {
	var list devpodv1alpha1.DevPodSnapshotList
	if err := r.List(ctx, &list, client.InNamespace(snap.Namespace)); err != nil {
		return fmt.Errorf("list snapshots: %w", err)
	}
	for i := range list.Items {
		o := &list.Items[i]
		if o.Name == snap.Name || o.Spec.Image != snap.Spec.Image || o.Labels[render.LabelOwner] != snap.Labels[render.LabelOwner] {
			continue
		}
		if o.Status.Phase != devpodv1alpha1.SnapshotSucceeded && o.Status.Phase != devpodv1alpha1.SnapshotFailed {
			continue
		}
		if o.CreationTimestamp.After(snap.CreationTimestamp.Time) {
			continue // a later save of the same address: it will do the tidying
		}
		if err := r.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete superseded snapshot %s: %w", o.Name, err)
		}
	}
	return nil
}

// notItsPushSecret: why the Secret name is not one snap may push with
// ("": it may) — another user's saved registry credentials, or what was
// typed for another snapshot — whoever wrote snap. A Secret that is not
// there is the push's to fail on, as before.
func (r *DevPodSnapshotReconciler) notItsPushSecret(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot, owner, name string) (string, error) {
	var sec corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: snap.Namespace}, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("get push secret: %w", err)
	}
	if c := metav1.GetControllerOf(&sec); c != nil && c.Kind == "DevPodSnapshot" && c.UID != snap.UID {
		// typed for another save: the same DevPod's alone (a save tried
		// again pushes with what was typed for the one that failed)
		var other devpodv1alpha1.DevPodSnapshot
		if err := r.Get(ctx, types.NamespacedName{Name: c.Name, Namespace: snap.Namespace}, &other); err != nil ||
			other.UID != c.UID || other.Spec.DevPodName != snap.Spec.DevPodName {
			return fmt.Sprintf("Secret %q holds the credentials typed for another DevPod's snapshot", name), nil
		}
	}
	saved := sec.Labels[devpodv1alpha1.RegistryCredentialsLabel] == "true" || strings.HasPrefix(name, devpodv1alpha1.RegistryCredentialsSecretPrefix)
	if saved && (sec.Labels[devpodv1alpha1.OwnerLabel] != owner || name != devpodv1alpha1.RegistryCredentialsSecretName(owner)) {
		return fmt.Sprintf("Secret %q is another user's saved registry credentials, not %s's", name, owner), nil
	}
	return "", nil
}

// materializePushAuth creates a dockerconfigjson Secret from inline
// credentials, sets pushSecretRef, and clears pushAuth in one update. A
// Secret of that name already there and not snap's is neither written
// nor taken: pushAuth is cleared and why is said (snap then fails).
func (r *DevPodSnapshotReconciler) materializePushAuth(ctx context.Context, snap *devpodv1alpha1.DevPodSnapshot) (why string, err error) {
	auth := snap.Spec.PushAuth
	registry := registryFromImage(snap.Spec.Image)

	dockerCfg, err := buildDockerConfigJSON(registry, auth.Username, auth.Password)
	if err != nil {
		return "", fmt.Errorf("build docker config: %w", err)
	}

	secretName := snap.Name + "-auth"
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: snap.Namespace,
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{
			".dockerconfigjson": dockerCfg,
		},
	}
	if err := controllerutil.SetControllerReference(snap, sec, r.Scheme); err != nil {
		return "", fmt.Errorf("set ownerref on auth secret: %w", err)
	}
	if err := r.Create(ctx, sec); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("create auth secret: %w", err)
		}
		var there corev1.Secret
		if err := r.Get(ctx, types.NamespacedName{Name: secretName, Namespace: snap.Namespace}, &there); err != nil {
			return "", fmt.Errorf("get auth secret: %w", err)
		}
		if !metav1.IsControlledBy(&there, snap) {
			snap.Spec.PushAuth = nil // (the password is not kept in the snapshot)
			if err := r.Update(ctx, snap); err != nil {
				return "", err
			}
			return fmt.Sprintf("Secret %q is there already and is not this snapshot's: the credentials typed for it are not written into it", secretName), nil
		}
	}

	snap.Spec.PushAuth = nil
	snap.Spec.PushSecretRef = &devpodv1alpha1.LocalObjectRef{Name: secretName}
	return "", r.Update(ctx, snap)
}

func registryFromImage(image string) string {
	// "host:port/repo:tag" → "host:port"
	// "repo:tag" (no slash) → "https://index.docker.io/v1/" (Docker Hub)
	slash := strings.IndexByte(image, '/')
	if slash < 0 {
		return "https://index.docker.io/v1/"
	}
	host := image[:slash]
	if !strings.ContainsAny(host, ".:") {
		return "https://index.docker.io/v1/"
	}
	return host
}

func buildDockerConfigJSON(registry, username, password string) ([]byte, error) {
	authStr := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	cfg := map[string]any{
		"auths": map[string]any{
			registry: map[string]string{
				"username": username,
				"password": password,
				"auth":     authStr,
			},
		},
	}
	return json.Marshal(cfg)
}

// SetupWithManager registers the controller with mgr.
func (r *DevPodSnapshotReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&devpodv1alpha1.DevPodSnapshot{}).
		Owns(&batchv1.Job{}).
		Owns(&corev1.Secret{}).
		Complete(r)
}
