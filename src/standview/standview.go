// Package standview builds the read-only status document behind the mounted
// stand dashboard. It keeps ten minutes of probe history and derives the
// fault list from plain driver values, so the page only has to render.
//
// The package depends on the standard library only. The owner of the driver
// maps its own snapshot into Input.
package standview

// Package: standview
// License: GPL-3.0 or later

import (
	"math"
	"sync"
	"time"
)

const (
	// HistoryBuckets is the number of history entries in every status.
	HistoryBuckets = 120

	historyStep    = 5 * time.Second
	startWindow    = 15 * time.Second
	stallDelay     = 10 * time.Second
	sampleInterval = 1 * time.Second
	freshInputWait = 100 * time.Millisecond
	statusVersion  = 1
)

// Fault names, in the priority order used by Status.Faults.
const (
	FaultControllerOffline = "controllerOffline"
	FaultStarting          = "starting"
	FaultProbeUnavailable  = "probeUnavailable"
	FaultFanStalled        = "fanStalled"
	FaultFanNoSignal       = "fanNoSignal"
	FaultDataStale         = "dataStale"
)

// Operating modes.
const (
	ModeAutomatic = "automatic"
	ModeManual    = "manual"
)

// Requested duty sources.
const (
	SourceCurve    = "curve"
	SourceManual   = "manual"
	SourceFallback = "fallback"
	SourceStartup  = "startup"
)

// Cooling states reported by the driver per fan channel.
const (
	coolingProbeUnavailable = "probe_unavailable"
	coolingManual           = "manual"
)

// Channel mirrors the driver's per-channel snapshot.
type Channel struct {
	ChannelId     int
	IsFan         bool
	IsProbe       bool
	Label         string
	Profile       string
	Valid         bool      // a valid read newer than the driver's stale interval
	LastValidAt   time.Time // zero = never
	Rpm           int
	TempC         float32
	Duty          int // -1 unknown
	DutyConfirmed bool
	DutyAt        time.Time // zero = never
	CoolingState  string    // "", "ok", "probe_unavailable", "manual"
	FallbackDuty  int       // 0 when not in fallback

	// SensorChannelId is, for a fan, the probe channel its curve reads. -1
	// when the curve reads something else, in manual mode and for probes.
	SensorChannelId int
}

// Input is one reading of the controller, as plain values.
type Input struct {
	Present    bool      // a controller instance was found
	Online     bool      // the instance is running and polled successfully of late
	Manual     bool      // the service runs with the global manual switch
	LastReadAt time.Time // zero = never
	Now        time.Time // the driver clock when the values were copied
	Channels   []Channel
}

// Status is the document served at /api/stand/status. Unknown numbers are
// null, never 0, and ages are milliseconds.
type Status struct {
	V               int              `json:"v"`
	ServiceUptimeMs int64            `json:"serviceUptimeMs"`
	Mode            string           `json:"mode"`
	Faults          []string         `json:"faults"`
	Controller      ControllerStatus `json:"controller"`
	Probe           ProbeStatus      `json:"probe"`
	Fan             FanStatus        `json:"fan"`
	Duty            DutyStatus       `json:"duty"`
	Cooling         CoolingStatus    `json:"cooling"`
	History         HistoryStatus    `json:"history"`

	// Pi is absent when the host has no Raspberry Pi sensors.
	Pi *PiStatus `json:"pi,omitempty"`
}

type ControllerStatus struct {
	Present       bool   `json:"present"`
	Online        bool   `json:"online"`
	LastReadAgeMs *int64 `json:"lastReadAgeMs"`
}

type ProbeStatus struct {
	ChannelId      *int     `json:"channelId"`
	Label          string   `json:"label"`
	Present        bool     `json:"present"`
	Valid          bool     `json:"valid"`
	Stale          bool     `json:"stale"`
	TempC          *float64 `json:"tempC"`
	AgeMs          *int64   `json:"ageMs"`
	LastValidTempC *float64 `json:"lastValidTempC"`
}

type FanStatus struct {
	ChannelId *int   `json:"channelId"`
	Present   bool   `json:"present"`
	Valid     bool   `json:"valid"`
	Stale     bool   `json:"stale"`
	Rpm       *int   `json:"rpm"`
	AgeMs     *int64 `json:"ageMs"`
}

type DutyStatus struct {
	Known     bool   `json:"known"`
	Percent   *int   `json:"percent"`
	Confirmed bool   `json:"confirmed"`
	Source    string `json:"source"`
	AgeMs     *int64 `json:"ageMs"`
}

type CoolingStatus struct {
	ProbeFault      bool   `json:"probeFault"`
	FallbackActive  bool   `json:"fallbackActive"`
	FallbackDuty    *int   `json:"fallbackDuty"`
	SensorChannelId *int   `json:"sensorChannelId"`
	Profile         string `json:"profile"`
}

// HistoryStatus carries HistoryBuckets entries, oldest first. The last entry
// is the bucket that is still being filled.
type HistoryStatus struct {
	StepMs      int64      `json:"stepMs"`
	NewestAgeMs *int64     `json:"newestAgeMs"`
	TempC       []*float64 `json:"tempC"`
}

type bucket struct {
	set   bool
	tempC float64
}

// View samples an input source and answers status requests. All methods are
// safe for concurrent use.
type View struct {
	now    func() time.Time
	source func() Input

	mu         sync.Mutex
	start      time.Time
	seenValid  bool
	stalling   bool
	stallSince time.Time
	ring       [HistoryBuckets]bucket
	head       int64 // absolute index of the newest bucket the ring covers
	newestAt   time.Time
	lastTemp   float64
	hasTemp    bool
	shownProbe int // channel id the history belongs to, -1 until one is known

	pi *PiMonitor // nil when the Pi's own readings are not reported

	last     Input     // the sampler's latest reading, for when the source is slow
	sampleAt time.Time // zero until the first sample

	freshWait func() <-chan time.Time
	fetchMu   sync.Mutex
	inFlight  *inputFetch
}

// New returns a View whose uptime starts at now().
func New(now func() time.Time, source func() Input) *View {
	return &View{
		now:        now,
		source:     source,
		start:      now(),
		shownProbe: -1,
		freshWait:  func() <-chan time.Time { return time.After(freshInputWait) },
	}
}

// SetFreshWait replaces the timer that bounds how long Status waits for a
// fresh reading of the source. Tests use it to take real time out of the
// picture. Call it before the view is shared.
func (v *View) SetFreshWait(wait func() <-chan time.Time) {
	v.freshWait = wait
}

// inputFetch is one call of the source on behalf of Status.
type inputFetch struct {
	done chan struct{}
	in   Input
}

// freshInput reads the source now, but waits for it only briefly. The source
// takes locks that other parts of the service can hold for seconds (a device
// call in progress holds the registry for its whole duration). At most one
// call of the source is in flight for Status at any time, however many
// requests arrive: later ones join it.
func (v *View) freshInput() (Input, bool) {
	v.fetchMu.Lock()
	fetch := v.inFlight
	if fetch == nil {
		fetch = &inputFetch{done: make(chan struct{})}
		v.inFlight = fetch
		go func() {
			fetch.in = v.source()
			v.fetchMu.Lock()
			v.inFlight = nil
			v.fetchMu.Unlock()
			close(fetch.done)
		}()
	}
	v.fetchMu.Unlock()

	select {
	case <-fetch.done:
		return fetch.in, true
	case <-v.freshWait():
		return Input{}, false
	}
}

// AttachPi adds the Raspberry Pi's own readings to every status. Call it
// before the view is shared. The monitor is sampled by its owner, not here:
// a slow sensor read must not hold up the stand.
func (v *View) AttachPi(monitor *PiMonitor) {
	v.pi = monitor
}

// Sample reads the source once and updates what needs continuity: the
// history and the stall timer. It is meant to be called once per second.
func (v *View) Sample() {
	in := v.source() // outside the lock: the source takes the driver's own lock
	now := v.now()

	v.mu.Lock()
	defer v.mu.Unlock()

	v.last = in
	v.sampleAt = now

	live := in.Present && in.Online
	fan, probe, shown := pickChannels(in)
	fanValid := live && fan != nil && fan.Valid
	probeValid := live && probe != nil && probe.Valid

	// The history and the last valid value belong to one probe. When another
	// one is shown they start over; a controller that is briefly not found
	// names no probe and changes nothing.
	if shown >= 0 && shown != v.shownProbe {
		if v.shownProbe >= 0 {
			v.ring = [HistoryBuckets]bucket{}
			v.newestAt = time.Time{}
			v.hasTemp = false
		}
		v.shownProbe = shown
	}

	index := v.bucketIndex(now)
	v.advance(index)
	if probeValid {
		temp := roundTenth(probe.TempC)
		v.ring[index%HistoryBuckets] = bucket{set: true, tempC: temp}
		v.newestAt = now
		v.lastTemp = temp
		v.hasTemp = true
	}
	if fanValid || probeValid {
		v.seenValid = true
	}

	stalled := fanValid && fan.Rpm == 0 && fan.Duty > 0
	if !stalled {
		v.stalling = false
	} else if !v.stalling {
		v.stalling = true
		v.stallSince = now
	}
}

// Status builds the document. The current values are read from the source
// now, so they are as fresh as the driver's; only the history and the stall
// timer come from the one-second sampler.
//
// Status never waits long for the source. When it does not answer in time,
// the sampler's last reading is used with ages that keep growing: a busy
// service shows values getting old, not an endpoint that hangs.
func (v *View) Status() Status {
	in, fresh := v.freshInput() // outside the lock, as in Sample
	now := v.now()

	v.mu.Lock()
	defer v.mu.Unlock()

	uptime := now.Sub(v.start)

	// Time passed here since the copy was taken; zero for a fresh one.
	var lag time.Duration
	if !fresh {
		in = v.last
		if !v.sampleAt.IsZero() {
			lag = now.Sub(v.sampleAt)
		}
	}

	// Driver times are aged against the driver clock of the same copy, so
	// no second clock enters an age.
	reference := in.Now
	if reference.IsZero() {
		reference = now.Add(-lag)
	}
	age := func(t time.Time) *int64 {
		if t.IsZero() {
			return nil
		}
		return ageMs(reference.Sub(t) + lag)
	}

	live := in.Present && in.Online
	fan, probe, shown := pickChannels(in)
	// For a moment after the shown probe changes, the sampler still holds the
	// previous probe's history and last value.
	sameProbe := shown < 0 || v.shownProbe < 0 || shown == v.shownProbe

	status := Status{
		V:               statusVersion,
		ServiceUptimeMs: uptime.Milliseconds(),
		Mode:            ModeAutomatic,
		Controller: ControllerStatus{
			Present:       in.Present,
			Online:        live,
			LastReadAgeMs: age(in.LastReadAt),
		},
	}

	if probe != nil {
		id := probe.ChannelId
		status.Probe.ChannelId = &id
		status.Probe.Label = probe.Label
		status.Probe.Present = true
		status.Probe.Valid = live && probe.Valid
		status.Probe.Stale = !status.Probe.Valid && !probe.LastValidAt.IsZero()
		status.Probe.AgeMs = age(probe.LastValidAt)
		if status.Probe.Valid {
			temp := roundTenth(probe.TempC)
			status.Probe.TempC = &temp
		}
	}
	switch {
	case status.Probe.TempC != nil:
		status.Probe.LastValidTempC = status.Probe.TempC
	case v.hasTemp && sameProbe:
		temp := v.lastTemp
		status.Probe.LastValidTempC = &temp
	}

	if fan != nil {
		id := fan.ChannelId
		status.Fan.ChannelId = &id
		status.Fan.Present = true
		status.Fan.Valid = live && fan.Valid
		status.Fan.Stale = !status.Fan.Valid && !fan.LastValidAt.IsZero()
		status.Fan.AgeMs = age(fan.LastValidAt)
		if status.Fan.Valid {
			rpm := fan.Rpm
			status.Fan.Rpm = &rpm
		}

		if fan.CoolingState == coolingManual {
			status.Mode = ModeManual
		}
		status.Cooling.Profile = fan.Profile
		status.Cooling.ProbeFault = fan.CoolingState == coolingProbeUnavailable
		if status.Cooling.ProbeFault && fan.FallbackDuty > 0 {
			duty := fan.FallbackDuty
			status.Cooling.FallbackActive = true
			status.Cooling.FallbackDuty = &duty
		}
		if sensor := sensorChannel(in, fan); sensor >= 0 {
			status.Cooling.SensorChannelId = &sensor
		}

		if fan.Duty >= 0 {
			percent := fan.Duty
			status.Duty.Known = true
			status.Duty.Percent = &percent
			status.Duty.Confirmed = fan.DutyConfirmed
			status.Duty.AgeMs = age(fan.DutyAt)
		}
	}
	if in.Manual {
		status.Mode = ModeManual
	}

	switch {
	case status.Mode == ModeManual:
		status.Duty.Source = SourceManual
	case status.Cooling.FallbackActive:
		status.Duty.Source = SourceFallback
	case fan == nil || fan.CoolingState == "":
		// The cooling loop has not decided yet; the hub runs its start value.
		status.Duty.Source = SourceStartup
	default:
		status.Duty.Source = SourceCurve
	}

	// The cooling loop reports a lost probe only while it runs. A probe that
	// has never given a reading is a fault in manual mode as well.
	probeNeverSeen := probe == nil || probe.LastValidAt.IsZero()
	stalled := v.stalling && status.Fan.Valid && fan.Rpm == 0 && fan.Duty > 0 &&
		now.Add(-lag).Sub(v.stallSince) >= stallDelay
	status.Faults = deriveFaults(faultFacts{
		starting:   uptime < startWindow && !v.seenValid && !status.Fan.Valid && !status.Probe.Valid,
		live:       live,
		probeFault: status.Cooling.ProbeFault || probeNeverSeen,
		fanStalled: stalled,
		fanValid:   status.Fan.Valid,
		anyStale:   status.Probe.Stale || status.Fan.Stale,
	})

	status.History = v.history(now, sameProbe)
	if v.pi != nil {
		// Its own lock, held only for a field copy; no sensor is read here.
		status.Pi = v.pi.Status()
	}
	return status
}

type faultFacts struct {
	starting   bool
	live       bool
	probeFault bool
	fanStalled bool
	fanValid   bool
	anyStale   bool
}

// deriveFaults returns the applicable faults, highest priority first. The
// start window and an offline controller each stand alone: no signal can be
// judged while they last.
func deriveFaults(f faultFacts) []string {
	if f.starting {
		return []string{FaultStarting}
	}
	if !f.live {
		return []string{FaultControllerOffline}
	}

	faults := []string{}
	if f.probeFault {
		faults = append(faults, FaultProbeUnavailable)
	}
	if f.fanStalled {
		faults = append(faults, FaultFanStalled)
	}
	if !f.fanValid {
		faults = append(faults, FaultFanNoSignal)
	}
	if len(faults) == 0 && f.anyStale {
		faults = append(faults, FaultDataStale)
	}
	return faults
}

// sensorChannel returns the probe channel the fan's curve reads, or -1 when
// the speed loop is not driving the fan from one of the hub's probes.
func sensorChannel(in Input, fan *Channel) int {
	if fan == nil || in.Manual || fan.CoolingState == coolingManual || fan.SensorChannelId < 0 {
		return -1
	}
	return fan.SensorChannelId
}

// pickChannels returns the lowest-numbered fan and the probe to show, or nil,
// and the channel id that probe has or would have (-1 when there is none).
//
// When the fan's curve reads a probe, that is the probe shown, also when
// nothing is fitted on its port: another probe's reading is not the control
// input. Otherwise it is the lowest-numbered probe.
func pickChannels(in Input) (fan, probe *Channel, shown int) {
	channels := in.Channels
	for i := range channels {
		channel := &channels[i]
		if channel.IsFan && (fan == nil || channel.ChannelId < fan.ChannelId) {
			fan = channel
		}
	}

	sensor := sensorChannel(in, fan)
	for i := range channels {
		channel := &channels[i]
		if !channel.IsProbe {
			continue
		}
		if sensor >= 0 {
			if channel.ChannelId == sensor {
				probe = channel
			}
		} else if probe == nil || channel.ChannelId < probe.ChannelId {
			probe = channel
		}
	}

	switch {
	case sensor >= 0:
		shown = sensor
	case probe != nil:
		shown = probe.ChannelId
	default:
		shown = -1
	}
	return fan, probe, shown
}

func (v *View) bucketIndex(now time.Time) int64 {
	elapsed := now.Sub(v.start)
	if elapsed < 0 {
		return 0
	}
	return int64(elapsed / historyStep)
}

// advance moves the ring forward to index, clearing every bucket it passes.
func (v *View) advance(index int64) {
	if index-v.head >= HistoryBuckets {
		v.ring = [HistoryBuckets]bucket{}
		v.head = index
		return
	}
	for v.head < index {
		v.head++
		v.ring[v.head%HistoryBuckets] = bucket{}
	}
}

// history returns the ring as of now. Without sameProbe the ring still holds
// another probe's readings and an empty history is returned.
func (v *View) history(now time.Time, sameProbe bool) HistoryStatus {
	history := HistoryStatus{
		StepMs: historyStep.Milliseconds(),
		TempC:  make([]*float64, HistoryBuckets),
	}
	if !sameProbe {
		return history
	}
	if !v.newestAt.IsZero() {
		history.NewestAgeMs = ageMs(now.Sub(v.newestAt))
	}

	current := v.bucketIndex(now)
	for i := range history.TempC {
		index := current - (HistoryBuckets - 1) + int64(i)
		// Buckets before the start, or newer than the last sample, are empty.
		if index < 0 || index > v.head {
			continue
		}
		if b := v.ring[index%HistoryBuckets]; b.set {
			temp := b.tempC
			history.TempC[i] = &temp
		}
	}
	return history
}

func ageMs(d time.Duration) *int64 {
	if d < 0 {
		d = 0
	}
	ms := d.Milliseconds()
	return &ms
}

func roundTenth(temp float32) float64 {
	return math.Round(float64(temp)*10) / 10
}

var (
	defaultMu   sync.Mutex
	defaultView *View
)

// Init starts the service-wide view: one sample now, then one per second for
// the life of the process, and the same for the Raspberry Pi's own sensors.
// A second call is ignored.
func Init(source func() Input) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	if defaultView != nil {
		return
	}

	pi := NewPiMonitor(time.Now, NewPiReader(PiHwmonRoot).Read)
	view := New(time.Now, source)
	view.AttachPi(pi)
	view.Sample()
	defaultView = view

	go func() {
		ticker := time.NewTicker(sampleInterval)
		defer ticker.Stop()
		for range ticker.C {
			view.Sample()
		}
	}()

	// The Pi's sensors get their own ticker, first read included, so that
	// nothing they do can delay the stand sampler or a status request.
	go func() {
		pi.Sample()
		ticker := time.NewTicker(sampleInterval)
		defer ticker.Stop()
		for range ticker.C {
			pi.Sample()
		}
	}()
}

// GetStatus returns the current status, or nil before Init.
func GetStatus() *Status {
	defaultMu.Lock()
	view := defaultView
	defaultMu.Unlock()
	if view == nil {
		return nil
	}

	status := view.Status()
	return &status
}
