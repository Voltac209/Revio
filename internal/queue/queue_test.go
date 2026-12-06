package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

func TestParseJobID(t *testing.T) {
	if id, err := ParseJobID([]byte(`{"job_id":42}`)); err != nil || id != 42 {
		t.Errorf("ParseJobID = %d, %v; want 42", id, err)
	}
	for _, body := range []string{`not json`, `{}`, `{"job_id":0}`, `{"job_id":-3}`} {
		if _, err := ParseJobID([]byte(body)); !errors.Is(err, ErrBadMessage) {
			t.Errorf("ParseJobID(%s) = %v, want ErrBadMessage", body, err)
		}
	}
}

// dialTest connects to the test RabbitMQ with throwaway queue names, and
// deletes them when the test ends. Skips if TEST_RABBITMQ_URL isn't set.
func dialTest(t *testing.T) (*Conn, Names) {
	t.Helper()
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("TEST_RABBITMQ_URL not set; skipping RabbitMQ test (run `make up`)")
	}
	names := NamesWithPrefix(fmt.Sprintf("test-%d", time.Now().UnixNano()))
	c, err := Dial(url, names)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() {
		if ch, err := c.conn.Channel(); err == nil {
			ch.QueueDelete(names.Queue, false, false, false)
			ch.QueueDelete(names.DeadQueue, false, false, false)
			ch.ExchangeDelete(names.Exchange, false, false)
			ch.ExchangeDelete(names.DeadExchange, false, false)
		}
		c.Close()
	})
	return c, names
}

// receive waits for one message.
func receive(t *testing.T, msgs <-chan amqp.Delivery) amqp.Delivery {
	t.Helper()
	select {
	case d := <-msgs:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("no message within 5s")
		return amqp.Delivery{}
	}
}

func TestPublishAndConsume(t *testing.T) {
	c, _ := dialTest(t)
	ctx := context.Background()

	if err := c.Publish(ctx, []int64{1, 2}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	msgs, err := c.Consume(10)
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	for _, want := range []int64{1, 2} {
		d := receive(t, msgs)
		got, err := ParseJobID(d.Body)
		if err != nil || got != want {
			t.Errorf("got job %d (%v), want %d", got, err, want)
		}
		if d.DeliveryMode != amqp.Persistent {
			t.Errorf("message not persistent")
		}
		d.Ack(false)
	}
}

// TestRejectedMessageGoesToDeadQueue checks an unreadable message, once
// rejected, ends up in the dead-letter queue instead of coming back.
func TestRejectedMessageGoesToDeadQueue(t *testing.T) {
	c, names := dialTest(t)
	ctx := context.Background()

	if err := c.Publish(ctx, []int64{7}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	msgs, err := c.Consume(1)
	if err != nil {
		t.Fatal(err)
	}
	receive(t, msgs).Nack(false, false)

	ch, err := c.conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	dead, err := ch.Consume(names.DeadQueue, "", true, false, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := ParseJobID(receive(t, dead).Body); got != 7 {
		t.Errorf("dead-letter queue has job %d, want 7", got)
	}
}
