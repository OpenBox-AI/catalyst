package lms

import "time"

// Service time by request size. A cold CPU process must also load the model.
// Start conservatively and learn from successful requests in this worker only.
type jevRouting struct {
	gpu, cpu, coldCPU [3]time.Duration
	credit            int
}

func jevSize(n int) int {
	if n < 1024 {
		return 0
	}
	if n < 4096 {
		return 1
	}
	return 2
}

func (r *jevRouting) record(backend string, n int, d time.Duration, cold bool) {
	index := jevSize(n)
	estimate := &r.gpu[index]
	switch backend {
	case "gpu":
		r.credit = min(4, r.credit+1)
	case "overflow":
		estimate = &r.cpu[index]
		if cold {
			estimate = &r.coldCPU[index]
		}
	default:
		return
	}
	if *estimate == 0 {
		*estimate = d
	} else {
		*estimate = (*estimate*3 + d) / 4
	}
}

// Keep the head on the GPU. Only move a later request if it can finish
// earlier on CPU, including startup, within its original deadline.
func (r *jevRouting) overflowIndex(queue []*jevRequest, cold bool, now time.Time) int {
	if r.credit < 4 || len(queue) < 2 {
		return -1
	}
	var gpuFinish time.Duration
	for i, req := range queue {
		index := jevSize(len(req.payload))
		gpu := r.gpu[index]
		if gpu == 0 {
			continue
		}
		gpuFinish += gpu
		cpu := r.cpu[index]
		if cpu == 0 {
			cpu = max(8*gpu, 900*time.Millisecond)
		}
		if cold {
			// The mapped model avoids repacking at launch. Allow extra
			// startup time until a cold measurement replaces the estimate.
			cpu += 350 * time.Millisecond
			if r.coldCPU[index] > 0 {
				cpu = r.coldCPU[index]
			}
		}
		deadline, _ := req.ctx.Deadline()
		if i > 0 && gpuFinish > cpu && now.Add(cpu).Before(deadline) {
			return i
		}
	}
	return -1
}
