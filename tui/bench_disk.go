package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

type DiskResult struct {
	Direct    bool    `json:"direct"`       // мимо page cache (O_DIRECT)
	FS        string  `json:"fs,omitempty"` //
	SizeMB    int     `json:"size_mb"`      // размер тестового файла
	SeqW      float64 `json:"seq_w"`        // последовательная запись блоками 1 МБ + fsync, МБ/с
	SeqR      float64 `json:"seq_r"`        // последовательное чтение, МБ/с
	RandR1    float64 `json:"rand_r1"`      // случайное чтение 4К, очередь 1, IOPS
	RandR1Lat float64 `json:"rand_r1_us"`   // его задержка, мкс
	RandR     float64 `json:"rand_r"`       // случайное чтение 4К, 16 потоков, IOPS
	RandW     float64 `json:"rand_w"`       // случайная запись 4К, 16 потоков, IOPS
	Fsync     float64 `json:"fsync_ms"`     // запись 4К + fdatasync, среднее, мс
	FsyncP99  float64 `json:"fsync_p99"`    // и 99-й перцентиль
}

// aligned: O_DIRECT требует буфер, выровненный по 4 КБ
func aligned(n int) []byte {
	b := make([]byte, n+4096)
	off := int(uintptr(unsafe.Pointer(&b[0])) & 4095)
	if off != 0 {
		off = 4096 - off
	}
	return b[off : off+n]
}

type diskTick func(stage string, frac, live float64)

func benchDisk(dir string, quick bool, tick diskTick) (*DiskResult, error) {
	sizeMB := 1024
	dur := 6 * time.Second
	if quick {
		sizeMB, dur = 256, 3*time.Second
	}
	if free := diskFree(dir); free >= 0 {
		for sizeMB > 64 && int64(sizeMB)<<20*3 > free {
			sizeMB /= 2
		}
		if int64(sizeMB)<<20*2 > free {
			return nil, fmt.Errorf("в %s меньше %d МБ свободно", dir, sizeMB*2)
		}
	}
	p := filepath.Join(dir, fmt.Sprintf(".hostpink-bench-%d", os.Getpid()))
	defer os.Remove(p)
	r := &DiskResult{SizeMB: sizeMB, FS: mountOf(dir)}

	// последовательная запись: случайные данные, чтобы сжатие на стороне хранилища не мухлевало
	f, direct, err := openDirect(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
	if err != nil {
		return nil, err
	}
	r.Direct = direct
	blk := aligned(1 << 20)
	rnd := rand.New(rand.NewPCG(3, 4))
	for i := 0; i < len(blk); i += 8 {
		*(*uint64)(unsafe.Pointer(&blk[i])) = rnd.Uint64()
	}
	start := time.Now()
	for i := 0; i < sizeMB; i++ {
		blk[0] = byte(i)
		if _, err := f.Write(blk); err != nil {
			f.Close()
			return nil, err
		}
		if i%16 == 0 {
			tick("seq", float64(i)/float64(sizeMB)*0.5, float64(i)/time.Since(start).Seconds())
		}
	}
	if err := datasync(f); err != nil {
		f.Close()
		return nil, err
	}
	f.Close()
	r.SeqW = round1(float64(sizeMB) / time.Since(start).Seconds())

	// последовательное чтение
	f, _, err = openDirect(p, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	start = time.Now()
	for i := 0; ; i++ {
		n, err := f.Read(blk)
		if n == 0 || err != nil {
			break
		}
		if i%16 == 0 {
			tick("seq", 0.5+float64(i)/float64(sizeMB)*0.5, float64(i)/time.Since(start).Seconds())
		}
	}
	r.SeqR = round1(float64(sizeMB) / time.Since(start).Seconds())
	f.Close()

	blocks := int64(sizeMB) << 20 / 4096
	// случайный 4К: очередь 1 — задержка, 16 потоков — потолок IOPS
	rr1, lat, err := randIO(p, blocks, 1, false, dur/2, func(fr, iops float64) { tick("rand", fr*0.3, iops) })
	if err != nil {
		return nil, err
	}
	r.RandR1, r.RandR1Lat = round1(rr1), round1(lat)
	rr, _, err := randIO(p, blocks, 16, false, dur, func(fr, iops float64) { tick("rand", 0.3+fr*0.35, iops) })
	if err != nil {
		return nil, err
	}
	r.RandR = round1(rr)
	rw, _, err := randIO(p, blocks, 16, true, dur, func(fr, iops float64) { tick("rand", 0.65+fr*0.35, iops) })
	if err != nil {
		return nil, err
	}
	r.RandW = round1(rw)

	// fsync: так пишет любая база данных, и на дешёвых VPS это обычно самое больное место
	f, err = os.OpenFile(p, os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	small := aligned(4096)
	var lats []float64
	start = time.Now()
	for time.Since(start) < dur/2 && len(lats) < 5000 {
		t := time.Now()
		if _, err := f.WriteAt(small, int64(len(lats)%1024)*4096); err != nil {
			return nil, err
		}
		if err := datasync(f); err != nil {
			return nil, err
		}
		ms := float64(time.Since(t).Microseconds()) / 1000
		lats = append(lats, ms)
		if len(lats)%20 == 0 {
			tick("fsync", time.Since(start).Seconds()/(dur/2).Seconds(), ms)
		}
	}
	if len(lats) == 0 {
		return nil, errors.New("fsync не отработал ни разу")
	}
	r.Fsync, r.FsyncP99 = round2(mean(lats)), round2(percentile(lats, 99))
	return r, nil
}

func randIO(p string, blocks int64, qd int, write bool, d time.Duration, tick func(frac, iops float64)) (iops, latUS float64, err error) {
	flag := os.O_RDONLY
	if write {
		flag = os.O_WRONLY
	}
	var ops atomic.Int64
	var lat atomic.Int64
	var done atomic.Bool
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i := 0; i < qd; i++ {
		f, _, e := openDirect(p, flag)
		if e != nil {
			return 0, 0, e
		}
		wg.Add(1)
		go func(i int, f *os.File) {
			defer wg.Done()
			defer f.Close()
			buf := aligned(4096)
			r := rand.New(rand.NewPCG(uint64(i), 9))
			for !done.Load() {
				off := r.Int64N(blocks) * 4096
				t := time.Now()
				var e error
				if write {
					_, e = f.WriteAt(buf, off)
				} else {
					_, e = f.ReadAt(buf, off)
				}
				if e != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = e
					}
					mu.Unlock()
					return
				}
				lat.Add(time.Since(t).Nanoseconds())
				ops.Add(1)
			}
		}(i, f)
	}
	start := time.Now()
	last := int64(0)
	for t := range time.Tick(250 * time.Millisecond) {
		cur := ops.Load()
		tick(min(1, t.Sub(start).Seconds()/d.Seconds()), float64(cur-last)*4)
		last = cur
		if t.Sub(start) >= d {
			break
		}
	}
	done.Store(true)
	wg.Wait()
	if firstErr != nil {
		return 0, 0, firstErr
	}
	n := ops.Load()
	if n == 0 {
		return 0, 0, errors.New("ни одной операции")
	}
	return float64(n) / time.Since(start).Seconds(), float64(lat.Load()) / float64(n) / 1000, nil
}
