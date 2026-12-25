// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

var errAmbiguousBinding = errors.New("oidc identity bound to more than one User, or to one being deleted")

func canLink(u *devpodv1alpha1.User) bool {
	return u.DeletionTimestamp == nil && u.Spec.OIDCSubject == "" && u.Annotations[oidcIssuerKey] == ""
}

// Only called after setting the issuer annotation. The provider's name is
// kept apart from the display name, which follows it when it changes (and
// at binding): a display name an admin set since stays until then. It
// never determines identity.
func setOIDCName(u *devpodv1alpha1.User, name string) bool {
	if name == "" || u.Annotations[oidcNameKey] == name {
		return false
	}
	u.Annotations[oidcNameKey] = name
	u.Spec.DisplayName = name
	return true
}

func (o *OIDC) hasBinding(u *devpodv1alpha1.User) bool {
	return u.DeletionTimestamp == nil && u.Spec.OIDCSubject != "" && u.Annotations[oidcIssuerKey] == o.issuer
}

// boundUser is the User an OIDC session is of, while the binding it was
// signed in by stands. The cache answers, on every request; one that does
// not have the binding (made a moment ago, by this replica or another) is
// no reason to refuse before the API server is asked.
func (s *Server) boundUser(ctx context.Context, sess Session) (*devpodv1alpha1.User, bool) {
	stands := func(u *devpodv1alpha1.User) bool {
		return s.OIDC.hasBinding(u) && sess.Binding == oidcBinding(u)
	}
	key := types.NamespacedName{Name: sess.User}
	var u devpodv1alpha1.User
	if err := s.Client.Get(ctx, key, &u); err == nil && stands(&u) {
		return &u, true
	}
	u = devpodv1alpha1.User{}
	if err := s.Reader.Get(ctx, key, &u); err == nil && stands(&u) {
		return &u, true
	}
	return nil, false
}

// Use the API reader, not the possibly stale informer, including after a
// different replica has just committed a binding.
func (s *Server) oidcUser(ctx context.Context, subject string) (*devpodv1alpha1.User, error) {
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(ctx, &users); err != nil {
		return nil, err
	}
	var match *devpodv1alpha1.User
	for i := range users.Items {
		u := &users.Items[i]
		if u.Spec.OIDCSubject == subject && u.Annotations[oidcIssuerKey] == s.OIDC.issuer {
			if match != nil || u.DeletionTimestamp != nil {
				return nil, errAmbiguousBinding
			}
			match = u
		}
	}
	return match, nil
}

func (s *Server) registerOIDC(w http.ResponseWriter, r *http.Request, p oidcPending) {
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
	s.commitOIDC(w, r, p, name, true)
}

func (s *Server) bindOIDC(w http.ResponseWriter, r *http.Request, p oidcPending) {
	var req struct {
		Proof string `json:"proof"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	enabled := p.Method == SignedInWithPassword && s.PasswordAuth || p.Method == SignedInWithLDAP && s.LDAPAuth != nil
	if err := dec.Decode(&req); err != nil || !enabled || p.Username == "" || p.UID == "" || p.Proof == "" || req.Proof != p.Proof {
		s.writeErr(w, http.StatusForbidden, "PROOF_REQUIRED", "请重新验证要绑定的账号", nil)
		return
	}
	s.commitOIDC(w, r, p, p.Username, false)
}

// User names are unique in Kubernetes; OIDC subjects are not. Nothing holds
// two commits of one identity apart, so each looks again after its write,
// and one that then finds the identity on more than its own User takes its
// write back. Of two at once at least one sees both (the later reader comes
// after both writes), so the identity is never left on two.
func (s *Server) commitOIDC(w http.ResponseWriter, r *http.Request, p oidcPending, name string, create bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	retry := func() {
		s.writeErr(w, http.StatusServiceUnavailable, "BINDING_UNAVAILABLE", "暂时无法保存绑定，请稍后重试", nil)
	}
	linked := func() {
		s.writeErr(w, http.StatusConflict, "ALREADY_LINKED", "该身份已绑定账号，请重新登录", nil)
	}
	existing, err := s.oidcUser(ctx, p.Subject)
	if err != nil {
		retry()
		return
	}
	if existing != nil {
		linked()
		return
	}
	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if !create {
		if err := s.Reader.Get(ctx, types.NamespacedName{Name: name}, u); err != nil || u.UID != p.UID || !canLink(u) {
			s.writeErr(w, http.StatusConflict, "NOT_LINKABLE", "账号已变更或已绑定，请重新验证", nil)
			return
		}
	}
	before := u.DeepCopy()
	if u.Annotations == nil {
		u.Annotations = map[string]string{}
	}
	u.Annotations[oidcIssuerKey] = p.Issuer
	u.Spec.OIDCSubject = p.Subject
	setOIDCName(u, p.DisplayName)
	if create {
		err = s.Client.Create(ctx, u)
	} else {
		err = s.Client.Update(ctx, u)
	}
	switch {
	case apierrors.IsAlreadyExists(err):
		s.writeErr(w, http.StatusConflict, "ALREADY_EXISTS", "用户名已被占用，请选择其他用户名或绑定已有账号", nil)
		return
	case err != nil:
		retry()
		return
	}
	if got, err := s.oidcUser(ctx, p.Subject); err != nil || got == nil || got.UID != u.UID {
		// not on this User alone (or it cannot be told): the write is taken back
		undo, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var uerr error
		if create {
			uerr = s.Client.Delete(undo, u, client.Preconditions{UID: &u.UID})
		} else {
			before.ResourceVersion = u.ResourceVersion
			uerr = s.Client.Update(undo, before)
		}
		if uerr != nil {
			// sign-in refuses an identity on two Users until one is cleared
			slog.Error("oidc binding not taken back", "user", u.Name, "err", uerr)
		}
		if errors.Is(err, errAmbiguousBinding) {
			linked()
		} else {
			retry()
		}
		return
	}
	s.signInOIDC(w, u)
	w.WriteHeader(http.StatusNoContent)
}
