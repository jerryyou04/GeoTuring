package realtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/cluster"
)

// Rooms is called only after admin authentication. Ask each live owner once
// for its local rooms, and read the queue once from the shared directory.
// A partial dashboard would make missing owners look like empty servers.
func (s *Server) Rooms(ctx context.Context) (any, error) {
	if s.node == nil {
		return s.AdminSnapshot(), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	members, err := s.node.Members(ctx)
	if err != nil || !slices.Contains(members, s.node.ID) {
		return nil, cluster.ErrUnavailable
	}
	tickets, err := s.node.Waiting(ctx)
	if err != nil {
		return nil, err
	}
	waiting := make([]object, 0, len(tickets))
	for _, t := range tickets {
		waiting = append(waiting, object{"socketId": t.Socket, "connected": !t.Held, "queuedAt": t.Since, "location": adminLocation(*t.Location)})
	}
	batches := make([][]object, len(members))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, id := range members {
		if id == s.node.ID {
			batches[i] = s.AdminSnapshot().Rooms
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			rooms, err := s.peerRooms(ctx, id)
			if err != nil {
				cancel()
				return
			}
			batches[i] = rooms
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, cluster.ErrUnavailable
	}
	rooms := make([]object, 0)
	for _, batch := range batches {
		rooms = append(rooms, batch...)
	}
	return roomSnapshot{GeneratedAt: time.Now().UnixMilli(), Waiting: waiting, Rooms: rooms, Instances: len(members)}, nil
}

func (s *Server) peerRooms(ctx context.Context, id string) ([]object, error) {
	addr, err := s.node.Address(ctx, id)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr+peerPath+"rooms", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(peerAuth, s.node.Token(id, "rooms"))
	res, err := peerHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, cluster.ErrUnavailable
	}
	var data struct{ Rooms []object }
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&data); err != nil || data.Rooms == nil {
		return nil, cluster.ErrUnavailable
	}
	return data.Rooms, nil
}
