package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// travelFakeServer 起一个假旅行站点，按脚本返回各端点响应，并记录收到的请求路径与 body。
func travelFakeServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := wbTravelBaseFor
	wbTravelBaseFor = func(string) string { return srv.URL }
	t.Cleanup(func() { wbTravelBaseFor = old })
	return srv
}

func TestWBTravelRoundArrived(t *testing.T) {
	var claimBody string
	travelFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			w.Write([]byte(`{"code":0,"data":{"state":"arrived","reward_credit":9,"location":{"name":"古镇客栈"}}}`))
		case strings.HasSuffix(r.URL.Path, "/claim"):
			b := make([]byte, 256)
			n, _ := r.Body.Read(b)
			claimBody = string(b[:n])
			w.Write([]byte(`{"code":0,"data":{"claimed_credit":9}}`))
		default:
			w.Write([]byte(`{"code":0,"data":{}}`))
		}
	})
	action, credit, _, err := WBTravelRound(context.Background(), wbAccount{})
	if err != nil {
		t.Fatal(err)
	}
	if action != "claim" || credit != 9 {
		t.Fatalf("want claim/9, got %s/%v", action, credit)
	}
	if !strings.Contains(claimBody, "{}") {
		t.Fatalf("claim should POST empty object, got %q", claimBody)
	}
}

func TestWBTravelRoundTravelingSkips(t *testing.T) {
	writes := 0
	travelFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writes++
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"code":0,"data":{"state":"traveling","location":{"name":"咖啡馆"}}}`))
	})
	action, _, _, err := WBTravelRound(context.Background(), wbAccount{})
	if err != nil || action != "traveling" {
		t.Fatalf("want traveling, got %s err=%v", action, err)
	}
	if writes != 0 {
		t.Fatalf("traveling must not trigger any write, got %d", writes)
	}
}

func TestWBTravelRoundIdleDeparts(t *testing.T) {
	var departBody string
	travelFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/config"):
			w.Write([]byte(`{"code":0,"data":{"locations":[{"id":2,"name":"健身房"},{"id":5,"name":"商场"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/depart"):
			b := make([]byte, 256)
			n, _ := r.Body.Read(b)
			departBody = string(b[:n])
			w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			w.Write([]byte(`{"code":0,"data":{"state":"idle"}}`))
		}
	})
	action, _, _, err := WBTravelRound(context.Background(), wbAccount{})
	if err != nil {
		t.Fatal(err)
	}
	if action != "depart:健身房" && action != "depart:商场" {
		t.Fatalf("unexpected action %q", action)
	}
	if !strings.Contains(departBody, "location_id") {
		t.Fatalf("depart should carry location_id, got %q", departBody)
	}
}

func TestWBTravelRoundLimit(t *testing.T) {
	writes := 0
	travelFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writes++
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"code":0,"data":{"state":"idle","daily_limit_reached":true}}`))
	})
	action, _, _, err := WBTravelRound(context.Background(), wbAccount{})
	if err != nil || action != "limit" {
		t.Fatalf("want limit, got %s err=%v", action, err)
	}
	if writes != 0 {
		t.Fatalf("daily limit must not trigger writes, got %d", writes)
	}
}

func TestWBTravel404MeansUnavailable(t *testing.T) {
	travelFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	_, _, _, err := WBTravelRound(context.Background(), wbAccount{})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("404 should surface for travel_off marking, got %v", err)
	}
}
