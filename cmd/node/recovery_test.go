package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestColdRestartAndSnapshotCatchup(t *testing.T) {
	c := newTestCluster(t, 3, true)
	leader := c.waitForLeader(electionBudget)
	peer := c.otherThan(leader)
	peer.stop()
	c.write(leader, "image-key", "in-image")
	code, body := leader.postJSON("/api/snapshot", nil)
	if code != 200 {
		t.Fatalf("snapshot: %d %v", code, body)
	}
	c.write(leader, "suffix-key", "after-image")
	peer.start()
	c.waitForKey(c.nodes, "suffix-key", "after-image", convergeBudget)
	if value, ok := peer.kvStore().Get("image-key"); !ok || value != "in-image" || peer.status().LastIncludedIndex == 0 {
		t.Fatal("follower did not install snapshot")
	}
	for _, node := range c.nodes {
		node.stop()
	}
	for _, node := range c.nodes {
		node.start()
	}
	c.waitForLeader(electionBudget)
	c.waitForKey(c.nodes, "image-key", "in-image", convergeBudget)
	c.waitForKey(c.nodes, "suffix-key", "after-image", convergeBudget)
}
func TestReadBarrierAndAdmission(t *testing.T) {
	c := newTestCluster(t, 3, true)
	leader := c.waitForLeader(electionBudget)
	c.write(leader, "barrier", "seen")
	for _, n := range c.nodes {
		code, body := n.getJSON("/get?key=barrier")
		if code != 200 || jsonBool(t, body, "linearizable") {
			t.Fatal("local read advertised as confirmed")
		}
	}
	code, body := leader.getJSON("/get?key=barrier&consistency=linearizable")
	if code != 200 || !jsonBool(t, body, "linearizable") || body["value"] != "seen" {
		t.Fatalf("barrier read: %d %v", code, body)
	}
	if code, _ := leader.postJSON("/add-peer", map[string]string{"id": "x"}); code != 501 {
		t.Fatal("online membership exposed")
	}
	for _, node := range c.nodes {
		if node != leader {
			node.stop()
		}
	}
	client := http.Client{Timeout: writeTimeout + 3*time.Second}
	resp, err := client.Get(leader.httpSrv.URL + "/get?key=barrier&consistency=linearizable")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 504 {
		t.Fatalf("isolated leader confirmed a read: %d", resp.StatusCode)
	}
	resp, err = client.Post(leader.httpSrv.URL+"/set", "application/json", strings.NewReader(`{"key":"partial",`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("malformed JSON returned %d", resp.StatusCode)
	}
}

func TestConcurrentBarrierAfterAcknowledgedWrites(t *testing.T) {
	cluster := newTestCluster(t, 3, false)
	leader := cluster.waitForLeader(electionBudget)
	var clients sync.WaitGroup
	for number := 0; number < 8; number++ {
		clients.Add(1)
		go func(number int) {
			defer clients.Done()
			key := fmt.Sprintf("client-%d", number)
			client := http.Client{Timeout: 12 * time.Second}
			body := fmt.Sprintf(`{"key":%q,"value":"confirmed"}`, key)
			resp, err := client.Post(leader.httpSrv.URL+"/set", "application/json", strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("write %s returned %d", key, resp.StatusCode)
				return
			}
			resp, err = client.Get(leader.httpSrv.URL + "/get?key=" + key + "&consistency=linearizable")
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			var result struct {
				Value        string
				Linearizable bool
			}
			if err = json.NewDecoder(resp.Body).Decode(&result); err != nil || !result.Linearizable || result.Value != "confirmed" {
				t.Errorf("after acknowledged write %s: %+v %v", key, result, err)
			}
		}(number)
	}
	clients.Wait()
}
