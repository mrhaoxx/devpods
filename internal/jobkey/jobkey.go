// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package jobkey derives the SSH keys of a job (design 2026-12-01). It
// carries nothing of Kubernetes: dp — and with it the supervisor, copied
// into every DevPod — uses it.
package jobkey

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"

	"golang.org/x/crypto/ssh"
)

// SecretKey: in a rank's own Secret, the private half of its job's key —
// at /etc/devpod/job-key in the rank, where dp reads it.
const SecretKey = "job-key"

// Path is where a rank finds its job's key.
const Path = "/etc/devpod/" + SecretKey

// SeedSecret: the Secret (in the DevPods' namespace, key "seed")
// holding this cluster's own seed for its jobs' keys — made once by the
// controller, known to nothing outside the cluster.
const SeedSecret = "devpod-job-key-seed"

// Key is the SSH key of a job (design 2026-12-01): its ranks hold the
// private half and trust the public half, so each runs commands in the
// others straight, without leaving the cluster — and nothing else holds
// it or is opened by it. It is derived from the cluster's seed
// (SeedSecret: this cluster's alone, so nobody of another cluster
// can work a job's key out) and the job's name, so nothing is kept per
// job: every rank's Secret gets the same one. The private half is written
// byte for byte the same each time (a Secret compared with what it should
// hold is not rewritten for nothing).
//
// It is of the job itself, not of its id alone: a job's id is short and is
// used again once the job is gone, and whoever kept the key of the job
// that had it before (root in its rank) must hold nothing of the next one.
// So its owner and UID go in. A rank made before its job's UID was said
// (uid ""): the key it had, from the id alone — a job running through an
// upgrade is not given another.
func Key(clusterSeed []byte, job, owner, uid string) (privPEM, authorizedLine []byte, err error) {
	if len(clusterSeed) == 0 || job == "" {
		return nil, nil, errors.New("job key: no cluster seed, or no job")
	}
	what := "devpod-job-key\x00" + job
	if uid != "" {
		what = "devpod-job-key-v2\x00" + owner + "\x00" + uid + "\x00" + job
	}
	return ed25519Pair(derive(clusterSeed, what), "devpod-job:"+job)
}

// RankHostKey is the host key of the rank (its DevPod's name) of the job
// whose key jobPriv is: derived from the two, so whoever holds the job's
// key — its ranks — knows each peer's host key, and checks it speaks to
// the peer; one who listens in a peer's place (on a shared machine, a
// port taken first) does not have it. The ranks of a job trust each
// other already (each runs commands in the others as root).
func RankHostKey(jobPriv []byte, rank string) (privPEM, publicLine []byte, err error) {
	raw, err := ssh.ParseRawPrivateKey(jobPriv)
	if err != nil {
		return nil, nil, fmt.Errorf("the job's key: %w", err)
	}
	key, ok := raw.(*ed25519.PrivateKey)
	if !ok || rank == "" {
		return nil, nil, errors.New("the job's key is not an ed25519 key, or no rank")
	}
	return ed25519Pair(derive(key.Seed(), "devpod-rank-host\x00"+rank), "devpod-rank:"+rank)
}

func derive(secret []byte, what string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(what))
	return mac.Sum(nil)
}

// ed25519Pair: the key of seed as an OpenSSH private key and its public
// line, with comment.
func ed25519Pair(seed []byte, comment string) (privPEM, publicLine []byte, err error) {
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, nil, err
	}
	bare := ssh.MarshalAuthorizedKey(sshPub)
	line := append(bare[:len(bare)-1:len(bare)-1], []byte(" "+comment+"\n")...)

	// openssh-key-v1, unencrypted (PROTOCOL.key): written here rather
	// than by ssh.MarshalPrivateKey, whose check number is random
	str := func(b []byte, s []byte) []byte {
		b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
		return append(b, s...)
	}
	check := seed[:4] // any number, twice: a reader checks they agree
	var inner []byte
	inner = append(inner, check...)
	inner = append(inner, check...)
	inner = str(inner, []byte(ssh.KeyAlgoED25519))
	inner = str(inner, pub)
	inner = str(inner, priv)
	inner = str(inner, []byte(comment))
	for i := byte(1); len(inner)%8 != 0; i++ {
		inner = append(inner, i)
	}
	out := []byte("openssh-key-v1\x00")
	out = str(out, []byte("none"))
	out = str(out, []byte("none"))
	out = str(out, nil)
	out = binary.BigEndian.AppendUint32(out, 1)
	out = str(out, sshPub.Marshal())
	out = str(out, inner)
	return pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: out}), line, nil
}
