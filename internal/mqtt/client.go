package mqtt

import (
	"fmt"
	"strings"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	paho "github.com/eclipse/paho.mqtt.golang"
)

type Client struct {
	inner  paho.Client
	prefix string
	qos    byte
}

func New(c config.MQTT) (*Client, error) {
	scheme := "tcp"
	if c.TLS {
		scheme = "ssl"
	}
	opts := paho.NewClientOptions().AddBroker(fmt.Sprintf("%s://%s:%d", scheme, c.Host, c.Port)).SetClientID(c.ClientID).SetUsername(c.Username).SetPassword(c.Password).SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(5 * time.Second).SetOrderMatters(false)
	m := &Client{prefix: strings.Trim(c.TopicPrefix, "/"), qos: c.QoS}
	m.inner = paho.NewClient(opts)
	token := m.inner.Connect()
	if !token.WaitTimeout(10 * time.Second) {
		return nil, fmt.Errorf("MQTT connection timeout")
	}
	if token.Error() != nil {
		return nil, token.Error()
	}
	return m, nil
}
func (c *Client) Publish(topic, value string) error {
	t := c.inner.Publish(c.prefix+"/"+strings.TrimLeft(topic, "/"), c.qos, true, value)
	if !t.WaitTimeout(10 * time.Second) {
		return fmt.Errorf("MQTT publish timeout")
	}
	return t.Error()
}
func (c *Client) Close() { c.inner.Disconnect(300) }
