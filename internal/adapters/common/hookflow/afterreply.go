package hookflow

// AfterReply holds work that must not delay a hook's response. An adapter
// defers Run before it starts writing, so the work follows the final write.
// The provider may still wait for the process to exit, so work stays bounded.
type AfterReply struct{ work []func() }

func (a *AfterReply) Add(work func()) { a.work = append(a.work, work) }

func (a *AfterReply) Run() {
	work := a.work
	a.work = nil
	for _, f := range work {
		f()
	}
}
