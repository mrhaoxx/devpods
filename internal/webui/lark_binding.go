// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func canLink(u *devpodv1alpha1.User) bool {
	return u.DeletionTimestamp == nil && u.Spec.OIDCSubject == "" && u.Annotations[larkIssuerKey] == ""
}

// Only called after setting the issuer annotation. The portal name is
// independent of the editable UI label and never determines identity.
func setLarkName(u *devpodv1alpha1.User, name string) bool {
	if name == "" || (u.Annotations[larkNameKey] == name && u.Spec.DisplayName == name) {
		return false
	}
	u.Annotations[larkNameKey] = name
	u.Spec.DisplayName = name
	return true
}

// Use the API reader, not the possibly stale informer, including after a
// different replica has just committed a binding.
func (s *Server) larkUser(ctx context.Context, subject string) (*devpodv1alpha1.User, error) {
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(ctx, &users); err != nil {
		return nil, err
	}
	var match *devpodv1alpha1.User
	for i := range users.Items {
		u := &users.Items[i]
		if u.Spec.OIDCSubject == subject && u.Annotations[larkIssuerKey] == s.Lark.issuer {
			if match != nil || u.DeletionTimestamp != nil {
				return nil, errors.New("ambiguous or deleting Lark user")
			}
			match = u
		}
	}
	return match, nil
}

// User names are unique in Kubernetes but OIDC subjects are not. Serialize
// the final lookup/write across replicas using one pre-installed Lease.
// The critical section is bounded well below the orphaned lease timeout.
// ResourceVersion fences competing acquisitions and stale releases.
func (s *Server) lockBindings(ctx context.Context) (func(), error) {
	var lease coordinationv1.Lease
	if err := s.Reader.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: "devpod-lark-bindings"}, &lease); err != nil {
		return nil, err
	}
	now := metav1.NowMicro()
	if lease.Spec.HolderIdentity != nil && lease.Spec.RenewTime != nil && now.Sub(lease.Spec.RenewTime.Time) < time.Minute {
		return nil, errors.New("binding in progress")
	}
	holder := randToken()
	duration := int32(60)
	lease.Spec = coordinationv1.LeaseSpec{HolderIdentity: &holder, RenewTime: &now, LeaseDurationSeconds: &duration}
	if err := s.Client.Update(ctx, &lease); err != nil {
		return nil, err
	}
	return func() {
		release, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		lease.Spec = coordinationv1.LeaseSpec{}
		_ = s.Client.Update(release, &lease)
	}, nil
}

func (s *Server) registerLark(w http.ResponseWriter, r *http.Request, p larkPending) {
	var req struct {
		Username string `json:"username"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || len(req.Username) > 32 {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "用户名无效，最多 32 个字符", nil)
		return
	}
	name, err := MapUsername("", req.Username)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请使用小写字母、数字和连字符，首尾不能为连字符", nil)
		return
	}
	if s.Admins[name] {
		s.writeErr(w, http.StatusConflict, "RESERVED", "该用户名已保留，请联系管理员或选择其他用户名", nil)
		return
	}
	s.commitLark(w, r, p, name, true)
}

func (s *Server) bindLark(w http.ResponseWriter, r *http.Request, p larkPending) {
	var req struct {
		Proof string `json:"proof"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	enabled := p.Method == SignedInWithPassword && s.PasswordAuth || p.Method == SignedInWithLDAP && s.LDAPAuth != nil || p.Method == "gitlab" && s.OAuth != nil
	if err := dec.Decode(&req); err != nil || !enabled || p.Username == "" || p.UID == "" || p.Proof == "" || req.Proof != p.Proof {
		s.writeErr(w, http.StatusForbidden, "PROOF_REQUIRED", "请重新验证要绑定的账号", nil)
		return
	}
	s.commitLark(w, r, p, p.Username, false)
}

func (s *Server) commitLark(w http.ResponseWriter, r *http.Request, p larkPending, name string, create bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	retry := func() {
		s.writeErr(w, http.StatusServiceUnavailable, "BINDING_UNAVAILABLE", "暂时无法保存绑定，请稍后重试", nil)
	}
	unlock, err := s.lockBindings(ctx)
	if err != nil {
		retry()
		return
	}
	defer unlock()
	existing, err := s.larkUser(ctx, p.Subject)
	if err != nil {
		retry()
		return
	}
	if existing != nil {
		s.writeErr(w, http.StatusConflict, "ALREADY_LINKED", "飞书身份已绑定，请重新登录", nil)
		return
	}
	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if !create {
		if err := s.Reader.Get(ctx, types.NamespacedName{Name: name}, u); err != nil || u.UID != p.UID || !canLink(u) {
			s.writeErr(w, http.StatusConflict, "NOT_LINKABLE", "账号已变更或已绑定，请重新验证", nil)
			return
		}
	}
	if u.Annotations == nil {
		u.Annotations = map[string]string{}
	}
	u.Annotations[larkIssuerKey] = p.Issuer
	u.Spec.OIDCSubject = p.Subject
	setLarkName(u, p.DisplayName)
	if create {
		err = s.Client.Create(ctx, u)
	} else {
		err = s.Client.Update(ctx, u)
	}
	switch {
	case apierrors.IsAlreadyExists(err):
		s.writeErr(w, http.StatusConflict, "ALREADY_EXISTS", "用户名已被占用，请选择其他用户名或绑定已有账号", nil)
	case err != nil:
		retry()
	default:
		s.signInLark(w, u)
		w.WriteHeader(http.StatusNoContent)
	}
}
