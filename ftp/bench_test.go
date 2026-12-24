package ftp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// These run against the in-process server, so the figures cover the client,
// the server and loopback together, and so do the allocations: they compare
// one revision with another, not this driver with a real network.
//
//	chore bench
//	chore bench -- -benchtime=1x

// BenchmarkUpload streams a file through CreateFile in 32 KiB writes, the
// size io.Copy uses.
func BenchmarkUpload(b *testing.B) {
	chunk := make([]byte, 32<<10)
	for i := range chunk {
		chunk[i] = byte(i)
	}
	for _, mb := range []int64{1, 10, 100} {
		b.Run(fmt.Sprintf("%dMB", mb), func(b *testing.B) {
			ft := startFTPServer(b)
			d := mount(b, ft)
			size := mb << 20

			b.SetBytes(size)
			b.ReportAllocs()
			for b.Loop() {
				w, err := d.CreateFile(context.Background(), "/upload.bin")
				if err != nil {
					b.Fatalf("CreateFile: %v", err)
				}
				for sent := int64(0); sent < size; sent += int64(len(chunk)) {
					if _, err := w.Write(chunk); err != nil {
						b.Fatalf("Write at %d: %v", sent, err)
					}
				}
				if err := w.Close(); err != nil {
					b.Fatalf("Close: %v", err)
				}
			}

			info, err := os.Stat(filepath.Join(ft.rootDir, "upload.bin"))
			if err != nil {
				b.Fatal(err)
			}
			if info.Size() != size {
				b.Fatalf("the server holds %d bytes, want %d", info.Size(), size)
			}
		})
	}
}

// BenchmarkListDir lists one flat directory of empty files.
func BenchmarkListDir(b *testing.B) {
	const files = 10000
	b.Run(fmt.Sprint(files), func(b *testing.B) {
		ft := startFTPServer(b)
		for i := range files {
			name := filepath.Join(ft.rootDir, fmt.Sprintf("file-%05d.txt", i))
			if err := os.WriteFile(name, nil, 0o600); err != nil {
				b.Fatal(err)
			}
		}
		d := mount(b, ft)

		b.ReportAllocs()
		for b.Loop() {
			entries, err := d.ListDir(context.Background(), "/")
			if err != nil {
				b.Fatalf("ListDir: %v", err)
			}
			if len(entries) != files {
				b.Fatalf("listed %d entries, want %d", len(entries), files)
			}
		}
	})
}

// BenchmarkStat separates what a new mount pays from what a mounted one does.
// The driver caches no metadata, so both ask the server: cold is Mount, with
// its connection and login, plus the first Stat; warm is a Stat over a
// connection the pool already holds.
func BenchmarkStat(b *testing.B) {
	setup := func(b *testing.B) *testFTP {
		ft := startFTPServer(b)
		if err := os.WriteFile(filepath.Join(ft.rootDir, "stat.txt"), []byte("stat"), 0o600); err != nil {
			b.Fatal(err)
		}
		return ft
	}
	stat := func(b *testing.B, d *FTPDriver) {
		info, err := d.Stat(context.Background(), "/stat.txt")
		if err != nil {
			b.Fatalf("Stat: %v", err)
		}
		if info.Size != 4 {
			b.Fatalf("size %d, want 4", info.Size)
		}
	}

	b.Run("cold", func(b *testing.B) {
		config := mountConfig(b, setup(b))
		b.ReportAllocs()
		for b.Loop() {
			d := &FTPDriver{}
			if err := d.Mount(context.Background(), config); err != nil {
				b.Fatalf("Mount: %v", err)
			}
			stat(b, d)
			b.StopTimer()
			if err := d.Unmount(context.Background()); err != nil {
				b.Fatalf("Unmount: %v", err)
			}
			b.StartTimer()
		}
	})

	b.Run("warm", func(b *testing.B) {
		d := mount(b, setup(b))
		stat(b, d)
		b.ReportAllocs()
		for b.Loop() {
			stat(b, d)
		}
	})
}
