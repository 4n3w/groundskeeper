package controller

import (
	"encoding/json"
	"strings"
	"time"
)

// KuredLockAnnotation is where kured keeps its lock, on its own DaemonSet.
const KuredLockAnnotation = "weave.works/kured-node-lock"

type kuredLock struct {
	NodeID  string        `json:"nodeID"`
	Created time.Time     `json:"created"`
	TTL     time.Duration `json:"TTL"`
}

type kuredMultiLock struct {
	MaxOwners int         `json:"maxOwners"`
	Locks     []kuredLock `json:"locks"`
}

// KuredLockHolders reads kured's lock annotation: who holds it, if anyone. Both of kured's formats: one holder
// (concurrency 1), or several (concurrency above 1). A lock past its TTL counts as free, as kured counts it.
func KuredLockHolders(annotation string, now time.Time) ([]string, error) {
	if strings.TrimSpace(annotation) == "" {
		return nil, nil
	}
	var multi kuredMultiLock
	if err := json.Unmarshal([]byte(annotation), &multi); err == nil && multi.MaxOwners > 0 {
		var holders []string
		for _, l := range multi.Locks {
			if live(l, now) {
				holders = append(holders, l.NodeID)
			}
		}
		return holders, nil
	}
	var single kuredLock
	if err := json.Unmarshal([]byte(annotation), &single); err != nil {
		return nil, err
	}
	if live(single, now) {
		return []string{single.NodeID}, nil
	}
	return nil, nil
}

func live(l kuredLock, now time.Time) bool {
	return l.NodeID != "" && (l.TTL <= 0 || now.Before(l.Created.Add(l.TTL)))
}
