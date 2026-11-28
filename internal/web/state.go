package web

import (
	"errors"
	"io/fs"
	"maps"
	"slices"
	"sync"

	"github.com/charmbracelet/log"

	"vorleser/internal/jobs"
	"vorleser/internal/jsonfile"
)

// kept apart from the jobs: Telegram reacts to every job update
type playerState struct {
	mu       sync.Mutex
	path     string
	onChange func()
	playerData
}

type playerData struct {
	Current   string             `json:"current,omitempty"`
	Positions map[string]float64 `json:"positions,omitempty"`
	UpNext    []string           `json:"up_next,omitempty"`
	Voices    map[string]string  `json:"voices,omitempty"`
}

func loadState(path string) *playerState {
	s := &playerState{path: path}
	if err := jsonfile.Read(path, &s.playerData); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("player state unreadable, starting fresh", "path", path, "err", err)
	}
	if s.Positions == nil {
		s.Positions = map[string]float64{}
	}
	if s.Voices == nil {
		s.Voices = map[string]string{}
	}
	return s
}

func (s *playerState) update(fn func(s *playerState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
	s.save()
	if s.onChange != nil {
		s.onChange()
	}
}

func (s *playerState) setPosition(id string, pos float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pos > 0 {
		s.Positions[id] = pos
	} else {
		delete(s.Positions, id)
	}
	s.save()
}

func (s *playerState) save() {
	if s.path == "" {
		return
	}
	if err := jsonfile.Write(s.path, s.playerData); err != nil {
		log.Warn("saving player state failed", "err", err)
	}
}

func (s *playerState) snapshot() playerData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return playerData{
		Current:   s.Current,
		Positions: maps.Clone(s.Positions),
		UpNext:    slices.Clone(s.UpNext),
		Voices:    maps.Clone(s.Voices),
	}
}

func (s *playerState) dropUpNext(id string) {
	s.UpNext = slices.DeleteFunc(s.UpNext, func(x string) bool { return x == id })
}

func (s *playerState) setCurrent(id string) {
	s.Current = id
	s.dropUpNext(id)
}

func (s *playerState) forget(id string) {
	delete(s.Positions, id)
	s.dropUpNext(id)
	if s.Current == id {
		s.Current = ""
	}
}

func (s *playerState) prune(all []jobs.Job) {
	alive := make(map[string]bool, len(all))
	for _, j := range all {
		alive[j.ID] = j.Status != jobs.Failed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.Positions {
		if _, ok := alive[id]; !ok {
			delete(s.Positions, id)
		}
	}
	s.UpNext = slices.DeleteFunc(s.UpNext, func(id string) bool { return !alive[id] || id == s.Current })
	if _, ok := alive[s.Current]; !ok {
		s.Current = ""
	}
	s.save()
}

func (s *playerState) replace(old, fresh jobs.Job) {
	s.update(func(s *playerState) {
		if pos, ok := s.Positions[old.ID]; ok && old.Duration > 0 {
			s.Positions[fresh.ID] = pos * fresh.Duration / old.Duration
		}
		delete(s.Positions, old.ID)
		if i := slices.Index(s.UpNext, old.ID); i >= 0 {
			s.UpNext[i] = fresh.ID
		}
		if s.Current == old.ID {
			s.Current = fresh.ID
		}
	})
}
