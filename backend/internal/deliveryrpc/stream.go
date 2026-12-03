package deliveryrpc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"strconv"
	"time"

	"chat-app/internal/deliveryrpc/deliverypb"
	"chat-app/internal/model"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const maxEventSize = 64 << 20

type OutboxReader interface {
	ReadDeliveries(context.Context, uint64, int) ([]model.DeliveryOutbox, error)
}

type deliveryServer struct {
	deliverypb.UnimplementedDeliveryServiceServer
	outbox OutboxReader
}

func NewServer(outbox OutboxReader, secret string) *grpc.Server {
	expected := "Bearer " + deliveryToken(secret)
	server := grpc.NewServer(grpc.MaxSendMsgSize(maxEventSize), grpc.StreamInterceptor(
		func(service any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			headers := metadata.ValueFromIncomingContext(stream.Context(), "authorization")
			if len(headers) != 1 || subtle.ConstantTimeCompare([]byte(headers[0]), []byte(expected)) != 1 {
				return status.Error(codes.Unauthenticated, "gRPC 投递凭证无效")
			}
			return handler(service, stream)
		}))
	deliverypb.RegisterDeliveryServiceServer(server, &deliveryServer{outbox: outbox})
	return server
}

// LoopbackAddress limits the plaintext service to local processes.
func LoopbackAddress(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	number, err := strconv.ParseUint(port, 10, 16)
	if ip == nil || !ip.IsLoopback() || err != nil || number == 0 {
		return fmt.Errorf("gRPC 地址须使用回环 IP 和有效端口: %s", addr)
	}
	return nil
}

func Dial(addr, secret string) (*grpc.ClientConn, error) {
	if err := LoopbackAddress(addr); err != nil {
		return nil, err
	}
	return grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(localCredentials(deliveryToken(secret))),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxEventSize)))
}

func deliveryToken(secret string) string {
	digest := sha256.Sum256([]byte("imchat/delivery-grpc/v1:" + secret))
	return hex.EncodeToString(digest[:])
}

type localCredentials string

func (c localCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(c)}, nil
}

func (localCredentials) RequireTransportSecurity() bool { return false }

func (s *deliveryServer) Subscribe(req *deliverypb.SubscribeRequest, stream deliverypb.DeliveryService_SubscribeServer) error {
	ctx := stream.Context()
	cursor := req.GetAfterSequence()
	const batchSize = 64
	for ctx.Err() == nil {
		query, cancel := context.WithTimeout(ctx, 5*time.Second)
		rows, err := s.outbox.ReadDeliveries(query, cursor, batchSize)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return status.FromContextError(ctx.Err()).Err()
			}
			log.Printf("读取 gRPC 投递记录失败: %v", err)
			return status.Error(codes.Unavailable, "暂时无法读取投递记录")
		}
		for _, row := range rows {
			if err := stream.Send(&deliverypb.DeliveryEvent{
				Sequence: *row.Sequence, MessageId: uint64(row.MessageID), OutboxPayload: row.Payload,
			}); err != nil {
				return err
			}
			cursor = *row.Sequence
		}
		if len(rows) < batchSize && !pause(ctx, 50*time.Millisecond) {
			break
		}
	}
	return status.FromContextError(ctx.Err()).Err()
}

// Follow resumes from the last event successfully handed to the local gateway.
func Follow(ctx context.Context, client deliverypb.DeliveryServiceClient, cursor uint64, consume func(uint64, []byte) error) {
	for ctx.Err() == nil {
		err := receive(ctx, client, &cursor, consume)
		if ctx.Err() != nil {
			return
		}
		log.Printf("gRPC 投递流中断，将从序号 %d 继续: %v", cursor, err)
		if !pause(ctx, time.Second) {
			return
		}
	}
}

func receive(ctx context.Context, client deliverypb.DeliveryServiceClient, cursor *uint64, consume func(uint64, []byte) error) error {
	subscription, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.Subscribe(subscription, &deliverypb.SubscribeRequest{AfterSequence: *cursor})
	if err != nil {
		return err
	}
	for {
		event, err := stream.Recv()
		if err != nil {
			return err
		}
		if event.GetSequence() <= *cursor {
			continue
		}
		if err := consume(event.GetMessageId(), event.GetOutboxPayload()); err != nil {
			return err
		}
		*cursor = event.GetSequence()
	}
}

func pause(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
