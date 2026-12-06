// Package queue sends and receives review-job messages through RabbitMQ.
// A message only carries a job ID; the job's details and state live in Postgres.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Names are the RabbitMQ exchanges and queues Revio uses.
type Names struct {
	Exchange     string // where new job messages are sent
	Queue        string // where workers read them from
	DeadExchange string // where unreadable messages are sent
	DeadQueue    string // where they wait for a person to look at them
}

// DefaultNames are the names used outside tests.
var DefaultNames = NamesWithPrefix("revio")

// NamesWithPrefix makes a full set of names starting with prefix.
// Tests use a random prefix so they don't touch real queues.
func NamesWithPrefix(prefix string) Names {
	return Names{
		Exchange:     prefix + ".jobs",
		Queue:        prefix + ".review_jobs",
		DeadExchange: prefix + ".dead",
		DeadQueue:    prefix + ".review_jobs.dead",
	}
}

const routingKey = "review"

// message is what goes over the wire.
type message struct {
	JobID int64 `json:"job_id"`
}

// ErrBadMessage means a message couldn't be read as a job message.
var ErrBadMessage = errors.New("bad job message")

// ParseJobID reads the job ID out of a message body.
func ParseJobID(body []byte) (int64, error) {
	var m message
	if err := json.Unmarshal(body, &m); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrBadMessage, err)
	}
	if m.JobID <= 0 {
		return 0, fmt.Errorf("%w: missing job_id", ErrBadMessage)
	}
	return m.JobID, nil
}

// Conn is an open connection to RabbitMQ with Revio's queues set up.
type Conn struct {
	conn  *amqp.Connection
	pub   *amqp.Channel // for sending; only one goroutine may use it
	names Names
}

// Dial connects to RabbitMQ and creates the exchanges and queues if they
// don't exist yet. Everything is durable, so it survives a RabbitMQ restart.
func Dial(url string, names Names) (*Conn, error) {
	conn, err := amqp.Dial(url)
	if err != nil {
		return nil, fmt.Errorf("connect to rabbitmq: %w", err)
	}
	pub, err := conn.Channel()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("open channel: %w", err)
	}
	if err := declare(pub, names); err != nil {
		conn.Close()
		return nil, err
	}
	// Confirm mode: RabbitMQ tells us when it has safely stored each message.
	if err := pub.Confirm(false); err != nil {
		conn.Close()
		return nil, fmt.Errorf("enable publisher confirms: %w", err)
	}
	return &Conn{conn: conn, pub: pub, names: names}, nil
}

// declare creates the exchanges and queues and connects them.
// Messages a worker rejects as unreadable go to the dead-letter queue.
func declare(ch *amqp.Channel, n Names) error {
	steps := []struct {
		what string
		do   func() error
	}{
		{"dead exchange", func() error { return ch.ExchangeDeclare(n.DeadExchange, "fanout", true, false, false, false, nil) }},
		{"dead queue", func() error { _, err := ch.QueueDeclare(n.DeadQueue, true, false, false, false, nil); return err }},
		{"dead binding", func() error { return ch.QueueBind(n.DeadQueue, "", n.DeadExchange, false, nil) }},
		{"jobs exchange", func() error { return ch.ExchangeDeclare(n.Exchange, "direct", true, false, false, false, nil) }},
		{"jobs queue", func() error {
			_, err := ch.QueueDeclare(n.Queue, true, false, false, false, amqp.Table{"x-dead-letter-exchange": n.DeadExchange})
			return err
		}},
		{"jobs binding", func() error { return ch.QueueBind(n.Queue, routingKey, n.Exchange, false, nil) }},
	}
	for _, s := range steps {
		if err := s.do(); err != nil {
			return fmt.Errorf("declare %s: %w", s.what, err)
		}
	}
	return nil
}

// Publish sends one message per job and waits until RabbitMQ confirms it
// has stored all of them. Messages are marked persistent, so they survive
// a RabbitMQ restart.
func (c *Conn) Publish(ctx context.Context, jobIDs []int64) error {
	confirms := make([]*amqp.DeferredConfirmation, 0, len(jobIDs))
	for _, id := range jobIDs {
		body, err := json.Marshal(message{JobID: id})
		if err != nil {
			return err
		}
		dc, err := c.pub.PublishWithDeferredConfirmWithContext(ctx, c.names.Exchange, routingKey, false, false, amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent,
			MessageId:    strconv.FormatInt(id, 10),
			Body:         body,
		})
		if err != nil {
			return fmt.Errorf("publish job %d: %w", id, err)
		}
		confirms = append(confirms, dc)
	}
	for i, dc := range confirms {
		ok, err := dc.WaitContext(ctx)
		if err != nil {
			return fmt.Errorf("confirm job %d: %w", jobIDs[i], err)
		}
		if !ok {
			return fmt.Errorf("rabbitmq refused job %d", jobIDs[i])
		}
	}
	return nil
}

// Consume starts receiving job messages on a new channel. RabbitMQ sends at
// most prefetch messages that haven't been acknowledged yet, so a busy
// worker isn't handed more than it can run. Each message must be acked
// (done) or nacked (rejected) by the receiver.
func (c *Conn) Consume(prefetch int) (<-chan amqp.Delivery, error) {
	ch, err := c.conn.Channel()
	if err != nil {
		return nil, fmt.Errorf("open channel: %w", err)
	}
	if err := ch.Qos(prefetch, 0, false); err != nil {
		return nil, fmt.Errorf("set prefetch: %w", err)
	}
	d, err := ch.Consume(c.names.Queue, "", false, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return d, nil
}

// Closed returns a channel that receives an error if the connection drops.
func (c *Conn) Closed() <-chan *amqp.Error {
	return c.conn.NotifyClose(make(chan *amqp.Error, 1))
}

// Close closes the connection. Messages received but not yet acked go back
// to the queue for another worker.
func (c *Conn) Close() error { return c.conn.Close() }
