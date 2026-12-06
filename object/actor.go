package object

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

var (
	actorCounter    uint64
	actorRegistry   = make(map[string]*Actor)
	actorRegistryMu sync.RWMutex
)

// RegisterActor adds an actor to the global process registry by name.
func RegisterActor(name string, act *Actor) bool {
	actorRegistryMu.Lock()
	defer actorRegistryMu.Unlock()
	actorRegistry[name] = act
	act.Mu.Lock()
	act.Name = name
	act.Mu.Unlock()
	return true
}

// WhereisActor looks up an actor by registered name.
func WhereisActor(name string) *Actor {
	actorRegistryMu.RLock()
	defer actorRegistryMu.RUnlock()
	return actorRegistry[name]
}

// UnregisterActor removes an actor from the registry.
func UnregisterActor(name string) {
	actorRegistryMu.Lock()
	defer actorRegistryMu.Unlock()
	delete(actorRegistry, name)
}

// ClearActorRegistry resets the actor registry (used for tests).
func ClearActorRegistry() {
	actorRegistryMu.Lock()
	defer actorRegistryMu.Unlock()
	actorRegistry = make(map[string]*Actor)
}

type ActorMessage struct {
	Payload Object
	ReplyTo chan Object
}

type ActorRunner func(handler Object, args []Object) (Object, error)

const maxActorOverflow = 65536

type Actor struct {
	ID             string
	Name           string
	Mailbox        chan *ActorMessage
	Handler        Object
	State          Object
	Status         string // "running", "stopped", "failed"
	LastError      string
	StopChan       chan struct{}
	Mu             sync.RWMutex
	Runner         ActorRunner
	queueMu        sync.Mutex
	overflow       []*ActorMessage
	overflowNotify chan struct{}
	stopClosed     bool
	loopRunning    bool
	loopDone       chan struct{}
}

func (a *Actor) Type() ObjectType { return ACTOR_OBJ }

func (a *Actor) Inspect() string {
	a.Mu.RLock()
	defer a.Mu.RUnlock()
	if a.Name != "" {
		return fmt.Sprintf("<actor %s id=%s status=%s>", a.Name, a.ID, a.Status)
	}
	return fmt.Sprintf("<actor id=%s status=%s>", a.ID, a.Status)
}

// NewActor creates and spawns a new Actor process.
func NewActor(handler Object, initialState Object, runner ActorRunner) *Actor {
	idNum := atomic.AddUint64(&actorCounter, 1)
	id := fmt.Sprintf("act_%d", idNum)

	if initialState == nil {
		initialState = &Null{}
	}

	stopChan := make(chan struct{})
	doneChan := make(chan struct{})
	act := &Actor{
		ID:             id,
		Mailbox:        make(chan *ActorMessage, 256),
		Handler:        handler,
		State:          initialState,
		Status:         "running",
		StopChan:       stopChan,
		Runner:         runner,
		overflowNotify: make(chan struct{}, 1),
		loopRunning:    true,
		loopDone:       doneChan,
	}

	go act.loop(stopChan, doneChan)
	return act
}

func (a *Actor) closeStopChanLocked() {
	if !a.stopClosed && a.StopChan != nil {
		a.stopClosed = true
		close(a.StopChan)
	}
}

func (a *Actor) flushOverflow() {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	for len(a.overflow) > 0 {
		select {
		case a.Mailbox <- a.overflow[0]:
			a.overflow[0] = nil
			a.overflow = a.overflow[1:]
		default:
			return
		}
	}
	if len(a.overflow) == 0 {
		a.overflow = nil
	}
}

func (a *Actor) loop(stopChan chan struct{}, doneChan chan struct{}) {
	defer func() {
		a.Mu.Lock()
		a.loopRunning = false
		a.Mu.Unlock()
		close(doneChan)
	}()

	for {
		select {
		case <-stopChan:
			a.Mu.Lock()
			if a.Status == "running" {
				a.Status = "stopped"
			}
			a.Mu.Unlock()
			return
		default:
		}

		a.flushOverflow()

		select {
		case <-stopChan:
			a.Mu.Lock()
			if a.Status == "running" {
				a.Status = "stopped"
			}
			a.Mu.Unlock()
			return

		case msg, ok := <-a.Mailbox:
			if !ok {
				a.Mu.Lock()
				if a.Status == "running" {
					a.Status = "stopped"
				}
				a.Mu.Unlock()
				return
			}
			a.flushOverflow()
			a.handleMessage(msg)

		case <-a.overflowNotify:
			a.flushOverflow()
		}
	}
}

func (a *Actor) handleMessage(msg *ActorMessage) {
	defer func() {
		if r := recover(); r != nil {
			errMsg := fmt.Sprintf("actor panic: %v", r)
			a.Mu.Lock()
			a.Status = "failed"
			a.LastError = errMsg
			a.Mu.Unlock()
			if msg.ReplyTo != nil {
				msg.ReplyTo <- &Error{Message: errMsg}
			}
			a.Mu.Lock()
			a.closeStopChanLocked()
			a.Mu.Unlock()
		}
	}()

	a.Mu.RLock()
	handler := a.Handler
	state := a.State
	runner := a.Runner
	a.Mu.RUnlock()

	var res Object
	var err error

	// If handler accepts 2 arguments, pass (payload, state)
	numParams := 1
	if cl, ok := handler.(*Closure); ok && cl.Fn != nil {
		numParams = cl.Fn.NumParameters
	}

	if runner != nil {
		if numParams >= 2 {
			res, err = runner(handler, []Object{msg.Payload, state})
		} else {
			res, err = runner(handler, []Object{msg.Payload})
		}
	} else if b, ok := handler.(*Builtin); ok {
		if numParams >= 2 {
			res = b.Fn(msg.Payload, state)
		} else {
			res = b.Fn(msg.Payload)
		}
	} else {
		err = fmt.Errorf("actor handler is not callable: %s", handler.Type())
	}

	if err != nil {
		a.Mu.Lock()
		a.Status = "failed"
		a.LastError = err.Error()
		a.Mu.Unlock()
		if msg.ReplyTo != nil {
			msg.ReplyTo <- &Error{Message: err.Error()}
		}
		a.Mu.Lock()
		a.closeStopChanLocked()
		a.Mu.Unlock()
		return
	}

	if res != nil && res.Type() != NULL_OBJ && numParams >= 2 {
		a.Mu.Lock()
		a.State = res
		a.Mu.Unlock()
	}

	if msg.ReplyTo != nil {
		if res == nil {
			res = &Null{}
		}
		msg.ReplyTo <- res
	}
}

func (a *Actor) enqueue(msg *ActorMessage) bool {
	a.Mu.RLock()
	status := a.Status
	a.Mu.RUnlock()

	if status != "running" {
		return false
	}

	a.queueMu.Lock()
	if len(a.overflow) == 0 {
		select {
		case a.Mailbox <- msg:
			a.queueMu.Unlock()
			return true
		default:
		}
	}
	if len(a.overflow) >= maxActorOverflow {
		a.queueMu.Unlock()
		return false
	}
	a.overflow = append(a.overflow, msg)
	a.queueMu.Unlock()

	if a.overflowNotify != nil {
		select {
		case a.overflowNotify <- struct{}{}:
		default:
		}
	}
	return true
}

// MailboxLen returns the total number of queued messages across Mailbox and overflow buffer.
func (a *Actor) MailboxLen() int {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	return len(a.Mailbox) + len(a.overflow)
}

// Send queues a message asynchronously into the actor's FIFO mailbox.
func (a *Actor) Send(payload Object) bool {
	return a.enqueue(&ActorMessage{Payload: payload})
}

// Ask sends a message synchronously and waits for a reply with timeout.
func (a *Actor) Ask(payload Object, timeout time.Duration) (Object, error) {
	a.Mu.RLock()
	status := a.Status
	stopChan := a.StopChan
	a.Mu.RUnlock()

	if status != "running" {
		return nil, fmt.Errorf("actor is not running (status: %s)", status)
	}

	replyChan := make(chan Object, 1)
	msg := &ActorMessage{
		Payload: payload,
		ReplyTo: replyChan,
	}

	if !a.enqueue(msg) {
		return nil, fmt.Errorf("failed to enqueue message to actor: %s", a.ID)
	}

	select {
	case res := <-replyChan:
		return res, nil
	case <-stopChan:
		select {
		case res := <-replyChan:
			return res, nil
		default:
		}
		return nil, fmt.Errorf("actor stopped while awaiting reply: %s", a.ID)
	case <-time.After(timeout):
		return nil, fmt.Errorf("ask timeout after %v", timeout)
	}
}

// Stop terminates the actor loop.
func (a *Actor) Stop() {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.Status == "running" {
		a.Status = "stopped"
	}
	a.closeStopChanLocked()
}

// Restart resets state and restarts processing loop if stopped or failed.
func (a *Actor) Restart(newState Object) {
	a.Mu.Lock()
	if a.Status == "running" {
		a.Mu.Unlock()
		return
	}
	a.closeStopChanLocked()
	oldDone := a.loopDone
	wasRunning := a.loopRunning
	a.Mu.Unlock()

	if wasRunning && oldDone != nil {
		<-oldDone
	}

	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.Status == "running" || a.loopRunning {
		return
	}
	if newState != nil {
		a.State = newState
	}
	a.Status = "running"
	a.LastError = ""
	stopChan := make(chan struct{})
	doneChan := make(chan struct{})
	a.StopChan = stopChan
	a.stopClosed = false
	a.loopDone = doneChan
	a.loopRunning = true
	if a.overflowNotify == nil {
		a.overflowNotify = make(chan struct{}, 1)
	}
	go a.loop(stopChan, doneChan)
}
