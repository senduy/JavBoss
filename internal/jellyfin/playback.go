package jellyfin

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"javboss/internal/common/logging"
	"javboss/internal/db"
	"javboss/internal/playback"
)

const (
	ticksPerMillisecond = int64(10_000)
	ticksPerSecond      = int64(10_000_000)
	maxResumeEntries    = 2048
	maxTickDelta        = 60 * time.Second
	activeSessionTTL    = 24 * time.Hour
	resumeMinTicks      = 5 * ticksPerSecond
)

type activePlayback struct {
	videoID       int64
	locationID    int64
	javID         int64
	jbSessionID   string
	accumulatedMS int64
	lastTickAt    time.Time
	paused        bool
}

type resumeEntry struct {
	ticks   int64
	updated time.Time
}

type playbackTracker struct {
	store  *db.Store
	mu     sync.Mutex
	active map[string]*activePlayback
	resume map[int64]resumeEntry
	now    func() time.Time
}

func newPlaybackTracker(store *db.Store) *playbackTracker {
	return &playbackTracker{
		store:  store,
		active: make(map[string]*activePlayback),
		resume: make(map[int64]resumeEntry),
		now:    time.Now,
	}
}

func (tracker *playbackTracker) videoStore() *db.Store {
	if tracker.store != nil {
		return tracker.store
	}
	return db.Default()
}

func (tracker *playbackTracker) Start(ctx context.Context, key string, videoID, locationID, javID, positionTicks int64, paused bool) {
	if videoID <= 0 {
		return
	}
	now := tracker.now()
	var prevDelta, prevTotal, prevVideoID int64
	var prevSessionID string
	var sameDelta, sameTotal int64
	var sameSessionID string
	var alreadyActive bool

	tracker.mu.Lock()
	tracker.pruneLocked(now)
	if existing := tracker.active[key]; existing != nil {
		if existing.videoID == videoID {
			sameDelta = tracker.advanceLocked(existing, now, paused)
			sameTotal = existing.accumulatedMS
			sameSessionID = existing.jbSessionID
			if locationID > 0 {
				existing.locationID = locationID
			}
			if locationID > 0 && positionTicks >= resumeMinTicks {
				tracker.setResumeLocked(locationID, positionTicks, now)
			}
			alreadyActive = true
		} else {
			prevDelta = tracker.advanceLocked(existing, now, true)
			prevTotal = existing.accumulatedMS
			prevSessionID = existing.jbSessionID
			prevVideoID = existing.videoID
			delete(tracker.active, key)
		}
	}
	tracker.mu.Unlock()

	if alreadyActive {
		if sameDelta > 0 && sameSessionID != "" {
			if err := playback.ReportSession(ctx, sameSessionID, videoID, sameTotal); err != nil {
				logging.Error("jellyfin report playback session video=%d: %v", videoID, err)
			}
		}
		return
	}
	if prevDelta > 0 && prevSessionID != "" && prevVideoID > 0 {
		if err := playback.ReportSession(ctx, prevSessionID, prevVideoID, prevTotal); err != nil {
			logging.Error("jellyfin flush previous playback session video=%d: %v", prevVideoID, err)
		}
	}

	if err := tracker.videoStore().IncrementVideoPlayCount(ctx, videoID); err != nil {
		logging.Error("jellyfin increment play count video=%d: %v", videoID, err)
	}
	jbSessionID, err := playback.CreateSession(videoID, javID)
	if err != nil {
		logging.Error("jellyfin create playback session video=%d: %v", videoID, err)
	}

	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tracker.pruneLocked(now)
	if existing := tracker.active[key]; existing == nil || existing.videoID != videoID {
		tracker.active[key] = &activePlayback{
			videoID:     videoID,
			locationID:  locationID,
			javID:       javID,
			jbSessionID: jbSessionID,
			lastTickAt:  now,
			paused:      paused,
		}
	}
	if locationID > 0 && positionTicks >= resumeMinTicks {
		tracker.setResumeLocked(locationID, positionTicks, now)
	}
}

func (tracker *playbackTracker) Progress(ctx context.Context, key string, videoID, locationID, javID, positionTicks, durationTicks int64, paused bool) {
	if videoID <= 0 {
		return
	}
	now := tracker.now()
	var prevDelta, prevTotal, prevVideoID int64
	var prevSessionID string

	tracker.mu.Lock()
	entry := tracker.active[key]
	if entry != nil && entry.videoID != videoID {
		prevDelta = tracker.advanceLocked(entry, now, true)
		prevTotal = entry.accumulatedMS
		prevSessionID = entry.jbSessionID
		prevVideoID = entry.videoID
		delete(tracker.active, key)
		entry = nil
	}
	if entry == nil {
		tracker.mu.Unlock()
		if prevDelta > 0 && prevSessionID != "" && prevVideoID > 0 {
			if err := playback.ReportSession(ctx, prevSessionID, prevVideoID, prevTotal); err != nil {
				logging.Error("jellyfin flush previous playback session video=%d: %v", prevVideoID, err)
			}
		}
		jbSessionID, err := playback.CreateSession(videoID, javID)
		if err != nil {
			logging.Error("jellyfin lazy create playback session video=%d: %v", videoID, err)
		}
		tracker.mu.Lock()
		tracker.pruneLocked(now)
		if existing := tracker.active[key]; existing != nil && existing.videoID == videoID {
			entry = existing
		} else {
			entry = &activePlayback{
				videoID:     videoID,
				locationID:  locationID,
				javID:       javID,
				jbSessionID: jbSessionID,
				lastTickAt:  now,
				paused:      paused,
			}
			tracker.active[key] = entry
		}
	}
	deltaMS := tracker.advanceLocked(entry, now, paused)
	sessionID := entry.jbSessionID
	totalMS := entry.accumulatedMS
	if locationID > 0 {
		tracker.updateResumeLocked(locationID, positionTicks, durationTicks, now)
	}
	tracker.mu.Unlock()

	if deltaMS > 0 && sessionID != "" {
		if err := playback.ReportSession(ctx, sessionID, videoID, totalMS); err != nil {
			if errors.Is(err, playback.ErrExpired) {
				newID, createErr := playback.CreateSession(videoID, javID)
				if createErr != nil {
					logging.Error("jellyfin recreate expired playback session video=%d: %v", videoID, createErr)
					return
				}
				tracker.mu.Lock()
				if cur := tracker.active[key]; cur == entry {
					cur.jbSessionID = newID
					cur.accumulatedMS = 0
				}
				tracker.mu.Unlock()
				return
			}
			logging.Error("jellyfin report playback session video=%d: %v", videoID, err)
		}
	}
}

func (tracker *playbackTracker) Stop(ctx context.Context, key string, videoID, locationID, javID, positionTicks, durationTicks int64) {
	now := tracker.now()
	tracker.mu.Lock()
	entry := tracker.active[key]
	var deltaMS, totalMS int64
	var sessionID string
	var trackedVideoID int64
	if entry != nil {
		deltaMS = tracker.advanceLocked(entry, now, true)
		sessionID = entry.jbSessionID
		totalMS = entry.accumulatedMS
		trackedVideoID = entry.videoID
		if locationID <= 0 {
			locationID = entry.locationID
		}
		delete(tracker.active, key)
	} else {
		trackedVideoID = videoID
	}
	if locationID > 0 {
		tracker.updateResumeLocked(locationID, positionTicks, durationTicks, now)
	}
	tracker.mu.Unlock()

	if deltaMS > 0 && sessionID != "" && trackedVideoID > 0 {
		if err := playback.ReportSession(ctx, sessionID, trackedVideoID, totalMS); err != nil {
			logging.Error("jellyfin final playback report video=%d: %v", trackedVideoID, err)
		}
	}
}

func (tracker *playbackTracker) ResumePosition(locationID int64) int64 {
	if locationID <= 0 {
		return 0
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	return tracker.resume[locationID].ticks
}

func (tracker *playbackTracker) SetResumePosition(locationID, positionTicks, durationTicks int64) {
	if locationID <= 0 {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tracker.updateResumeLocked(locationID, positionTicks, durationTicks, tracker.now())
}

// ResumeLocationIDs returns in-progress location IDs sorted by most recent update.
func (tracker *playbackTracker) ResumeLocationIDs() []int64 {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	type item struct {
		id      int64
		updated time.Time
	}
	list := make([]item, 0, len(tracker.resume))
	for id, entry := range tracker.resume {
		if entry.ticks >= resumeMinTicks {
			list = append(list, item{id: id, updated: entry.updated})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].updated.Equal(list[j].updated) {
			return list[i].id < list[j].id
		}
		return list[i].updated.After(list[j].updated)
	})
	ids := make([]int64, len(list))
	for i, entry := range list {
		ids[i] = entry.id
	}
	return ids
}

func (tracker *playbackTracker) advanceLocked(entry *activePlayback, now time.Time, paused bool) int64 {
	var deltaMS int64
	if !entry.paused && now.After(entry.lastTickAt) {
		delta := now.Sub(entry.lastTickAt)
		if delta > maxTickDelta {
			delta = maxTickDelta
		}
		deltaMS = delta.Milliseconds()
		entry.accumulatedMS += deltaMS
	}
	entry.lastTickAt = now
	entry.paused = paused
	return deltaMS
}

func (tracker *playbackTracker) updateResumeLocked(locationID, positionTicks, durationTicks int64, now time.Time) {
	if positionTicks < resumeMinTicks || (durationTicks > 0 && positionTicks >= durationTicks*9/10) {
		delete(tracker.resume, locationID)
		return
	}
	tracker.setResumeLocked(locationID, positionTicks, now)
}

func (tracker *playbackTracker) setResumeLocked(locationID, ticks int64, now time.Time) {
	if _, exists := tracker.resume[locationID]; !exists && len(tracker.resume) >= maxResumeEntries {
		var oldestID int64
		var oldestTime time.Time
		for id, entry := range tracker.resume {
			if oldestID == 0 || entry.updated.Before(oldestTime) {
				oldestID = id
				oldestTime = entry.updated
			}
		}
		if oldestID != 0 {
			delete(tracker.resume, oldestID)
		}
	}
	tracker.resume[locationID] = resumeEntry{ticks: ticks, updated: now}
}

func (tracker *playbackTracker) pruneLocked(now time.Time) {
	for key, entry := range tracker.active {
		if now.Sub(entry.lastTickAt) >= activeSessionTTL {
			delete(tracker.active, key)
		}
	}
}
