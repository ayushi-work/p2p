package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

type Peer struct {
	ID        string
	Address   string
	Balancer  string
	HashIndex map[string]bool
	mu        sync.RWMutex
	load      int
}

var peer Peer

//register with balancer on startup
func registerWithBalancer() {
	body, _ := json.Marshal(map[string]string{
		"id":      peer.ID,
		"address": peer.Address,
	})
	resp, err := http.Post(peer.Balancer+"/registerPeer", "application/json", bytes.NewReader(body))
	if err != nil {
		log.Fatalf("failed to register with balancer: %v", err)
	}
	resp.Body.Close()
	log.Println("registered with balancer:", peer.Balancer)
}

//verifyHashHandler expects { "hash": "<hex>" } and returns { "match": bool }
func verifyHashHandler(w http.ResponseWriter, r *http.Request) {
	type Req struct{ Hash string }
	type Resp struct{ Match bool }
	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	peer.mu.RLock()
	_, ok := peer.HashIndex[req.Hash]
	peer.mu.RUnlock()
	json.NewEncoder(w).Encode(Resp{Match: ok})
}

//addHashHandler expects { "hash": "<hex>" } and adds to local index
func addHashHandler(w http.ResponseWriter, r *http.Request) {
	type Req struct{ Hash string }
	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	peer.mu.Lock()
	peer.HashIndex[req.Hash] = true
	peer.mu.Unlock()
	w.Write([]byte("ok"))
}

//processHandler expects JSON { "b64": "<base64 png bytes>" } and returns { "b64": "<base64 png bytes>" }
//it runs dithering on the received PNG chunk and returns the processed PNG bytes.
func processHandler(w http.ResponseWriter, r *http.Request) {
	type Req struct{ B64 string }
	type Resp struct{ B64 string }

	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(req.B64)
	if err != nil {
		http.Error(w, "invalid base64", http.StatusBadRequest)
		return
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		http.Error(w, "invalid png", http.StatusBadRequest)
		return
	}

	peer.mu.Lock()
	peer.load++
	peer.mu.Unlock()

	//process (dither)
	out := dither(img)

	peer.mu.Lock()
	peer.load--
	peer.mu.Unlock()

	var buf bytes.Buffer
	png.Encode(&buf, out)
	enc := base64.StdEncoding.EncodeToString(buf.Bytes())
	json.NewEncoder(w).Encode(Resp{B64: enc})
}

//simple grayscale Floyd–Steinberg dithering
func dither(src image.Image) *image.Gray {
	b := src.Bounds()
	// copy to grayscale image
	gray := image.NewGray(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			g := color.GrayModel.Convert(src.At(x, y)).(color.Gray)
			gray.SetGray(x, y, g)
		}
	}
	//Error diffusion
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			old := int(gray.GrayAt(x, y).Y)
			newv := 0
			if old > 128 {
				newv = 255
			}
			quantErr := old - newv
			gray.SetGray(x, y, color.Gray{Y: uint8(newv)})
			//distribute to neighbors
			if x+1 < b.Max.X {
				addErr(gray, x+1, y, quantErr*7/16)
			}
			if x-1 >= b.Min.X && y+1 < b.Max.Y {
				addErr(gray, x-1, y+1, quantErr*3/16)
			}
			if y+1 < b.Max.Y {
				addErr(gray, x, y+1, quantErr*5/16)
			}
			if x+1 < b.Max.X && y+1 < b.Max.Y {
				addErr(gray, x+1, y+1, quantErr*1/16)
			}
		}
	}
	return gray
}

func addErr(img *image.Gray, x, y, errVal int) {
	orig := int(img.GrayAt(x, y).Y)
	v := orig + errVal
	if v < 0 {
		v = 0
	}
	if v > 255 {
		v = 255
	}
	img.SetGray(x, y, color.Gray{Y: uint8(v)})
}

func statusHandler(w http.ResponseWriter, r *http.Request) {
	peer.mu.RLock()
	defer peer.mu.RUnlock()
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":    peer.ID,
		"load":  peer.load,
		"count": len(peer.HashIndex),
	})
}

func main() {
	if len(os.Args) < 4 {
		log.Fatal("Usage: peer <peer_id> <address> <balancer_url>")
	}
	peer = Peer{
		ID:        os.Args[1],
		Address:   os.Args[2],
		Balancer:  os.Args[3],
		HashIndex: make(map[string]bool),
	}
	go func() {
		//allow balancer to start if needed
		time.Sleep(300 * time.Millisecond)
		registerWithBalancer()
	}()
	http.HandleFunc("/verifyHash", verifyHashHandler)
	http.HandleFunc("/addHash", addHashHandler)
	http.HandleFunc("/process", processHandler)
	http.HandleFunc("/status", statusHandler)

	//strip "http://" prefix if present
	addr := peer.Address
	if len(addr) > 7 && addr[:7] == "http://" {
		addr = addr[7:]
	}

	log.Println("peer listening at", peer.Address)
	log.Fatal(http.ListenAndServe(addr, nil))
}