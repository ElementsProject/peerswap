package lnd

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/elementsproject/peerswap/log"

	"github.com/cenkalti/backoff/v4"
	"github.com/elementsproject/peerswap/lightning"
	"github.com/elementsproject/peerswap/onchain"
	"github.com/elementsproject/peerswap/swap"
	grpc_retry "github.com/grpc-ecosystem/go-grpc-middleware/retry"
	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/lightningnetwork/lnd/lnrpc/routerrpc"
	"github.com/lightningnetwork/lnd/lnrpc/walletrpc"
	"github.com/lightningnetwork/lnd/lnwire"
	"github.com/lightningnetwork/lnd/routing"
	"github.com/lightningnetwork/lnd/routing/route"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Client combines multiple methods, functions and watchers to a service that
// is consumed by the swap service. Client fulfills the swap.LightningClient
// interface.
// TODO: Rework the swap.LightningClient interface to separate the watchers from
// the client service. This will make it easier to test and more modular to use.
type Client struct {
	lndClient    lnrpc.LightningClient
	walletClient walletrpc.WalletKitClient
	routerClient routerrpc.RouterClient

	bitcoinOnChain  *onchain.BitcoinOnChain
	paymentWatcher  *PaymentWatcher
	messageListener *MessageListener

	cc  *grpc.ClientConn
	ctx context.Context

	invoiceSubscriptions map[string]interface{}
	pubkey               string

	sync.Mutex
}

func NewClient(
	ctx context.Context,
	cc *grpc.ClientConn,
	paymentWatcher *PaymentWatcher,
	messageListener *MessageListener,
	chain *onchain.BitcoinOnChain,
) (*Client, error) {
	lndClient := lnrpc.NewLightningClient(cc)
	walletClient := walletrpc.NewWalletKitClient(cc)
	routerClient := routerrpc.NewRouterClient(cc)

	gi, err := lndClient.GetInfo(ctx, &lnrpc.GetInfoRequest{})
	if err != nil {
		return nil, err
	}
	return &Client{
		lndClient:            lndClient,
		walletClient:         walletClient,
		routerClient:         routerClient,
		paymentWatcher:       paymentWatcher,
		messageListener:      messageListener,
		bitcoinOnChain:       chain,
		cc:                   cc,
		ctx:                  ctx,
		pubkey:               gi.IdentityPubkey,
		invoiceSubscriptions: make(map[string]interface{}),
	}, nil
}

// CanSpend has no functionality, it is just here to fulfill the interface.
func (l *Client) CanSpend(amtMsat uint64) error {
	return nil
}

// getMaxHtlcAmtMsat returns the maximum htlc amount in msat for a channel.
// If for some reason it cannot be retrieved, return 0.
func (l *Client) getMaxHtlcAmtMsat(chanId uint64, pubkey string) (uint64, error) {
	var maxHtlcAmtMsat uint64 = 0
	r, err := l.lndClient.GetChanInfo(context.Background(), &lnrpc.ChanInfoRequest{
		ChanId: chanId,
	})
	if err != nil {
		// Ignore err because channel graph information is not always set.
		return maxHtlcAmtMsat, nil
	}
	if r.Node1Pub == pubkey {
		maxHtlcAmtMsat = r.GetNode1Policy().GetMaxHtlcMsat()
	} else if r.Node2Pub == pubkey {
		maxHtlcAmtMsat = r.GetNode2Policy().GetMaxHtlcMsat()
	}
	return maxHtlcAmtMsat, nil
}

// HasChannel checks the requested channel against the active peer in LND.
func (l *Client) HasChannel(peerID, scid string) (bool, error) {
	key, err := hex.DecodeString(peerID)
	if err != nil {
		return false, err
	}
	res, err := l.lndClient.ListChannels(l.ctx, &lnrpc.ListChannelsRequest{Peer: key, ActiveOnly: true})
	if err != nil {
		return false, err
	}
	id := lightning.Scid(scid).LndStyle()
	for _, ch := range res.GetChannels() {
		channelID := lnwire.NewShortChanIDFromInt(ch.GetChanId())
		if ch.GetRemotePubkey() == peerID && channelID.String() == id {
			return ch.GetActive(), nil
		}
	}
	return false, nil
}

// SpendableMsat returns an estimate of the total we could send through the
// channel with given scid.
func (l *Client) SpendableMsat(scid string) (uint64, error) {
	s := lightning.Scid(scid)
	r, err := l.lndClient.ListChannels(context.Background(), &lnrpc.ListChannelsRequest{
		ActiveOnly:   false,
		InactiveOnly: false,
		PublicOnly:   false,
		PrivateOnly:  false,
	})
	if err != nil {
		return 0, err
	}
	for _, ch := range r.Channels {
		channelShortId := lnwire.NewShortChanIDFromInt(ch.ChanId)
		if channelShortId.String() == s.LndStyle() {
			if err = l.checkChannel(ch); err != nil {
				return 0, err
			}
			maxHtlcAmtMsat, err := l.getMaxHtlcAmtMsat(ch.ChanId, l.pubkey)
			if err != nil {
				return 0, err
			}
			spendable := (uint64(ch.GetLocalBalance()) -
				ch.GetLocalConstraints().GetChanReserveSat()) * 1000
			// since the max htlc limit is not always set reliably,
			// the check is skipped if it is not set.
			if maxHtlcAmtMsat == 0 {
				return spendable, nil
			}
			return min(maxHtlcAmtMsat, spendable), nil

		}
	}
	return 0, fmt.Errorf("could not find a channel with scid: %s", scid)
}

// ReceivableMsat returns an estimate of the total we could receive through the
// channel with given scid.
func (l *Client) ReceivableMsat(scid string) (uint64, error) {
	s := lightning.Scid(scid)
	r, err := l.lndClient.ListChannels(context.Background(), &lnrpc.ListChannelsRequest{
		ActiveOnly:   false,
		InactiveOnly: false,
		PublicOnly:   false,
		PrivateOnly:  false,
	})
	if err != nil {
		return 0, err
	}
	for _, ch := range r.Channels {
		channelShortId := lnwire.NewShortChanIDFromInt(ch.ChanId)
		if channelShortId.String() == s.LndStyle() {
			if err = l.checkChannel(ch); err != nil {
				return 0, err
			}
			maxHtlcAmtMsat, err := l.getMaxHtlcAmtMsat(ch.ChanId, ch.GetRemotePubkey())
			if err != nil {
				return 0, err
			}
			receivable := (uint64(ch.GetRemoteBalance()) -
				ch.GetRemoteConstraints().GetChanReserveSat()) * 1000
			// since the max htlc limit is not always set reliably,
			// the check is skipped if it is not set.
			if maxHtlcAmtMsat == 0 {
				return receivable, nil
			}
			return min(maxHtlcAmtMsat, receivable), nil
		}
	}
	return 0, fmt.Errorf("could not find a channel with scid: %s", scid)
}

// checkChannel checks that a channel channel peer is connected and that the
// channel is active.
func (l *Client) checkChannel(ch *lnrpc.Channel) error {
	if !ch.Active {
		return fmt.Errorf("channel not active")
	}
	if !l.isPeerConnected(ch.RemotePubkey) {
		return fmt.Errorf("peer is not connected")
	}
	return nil
}

// isPeerConnected returns `true` if the peer can be found in `listpeers`.
func (l *Client) isPeerConnected(pubkey string) bool {
	r, err := l.lndClient.ListPeers(context.Background(), &lnrpc.ListPeersRequest{})
	if err != nil {
		return false
	}
	for _, peer := range r.Peers {
		if peer.PubKey == pubkey {
			return true
		}
	}
	return false

}

// Implementation returns the name of the lightning network client
// implementation.
func (l *Client) Implementation() string {
	return "LND"
}

func (l *Client) StartListening() error {
	return l.messageListener.Start()
}

func (l *Client) AddPaymentNotifier(swapId string, payreq string, invoiceType swap.InvoiceType) {
	l.paymentWatcher.AddWaitForPayment(swapId, payreq, invoiceType)
}

func (l *Client) DecodePayreq(payreq string) (paymentHash string, amountMsat uint64, finalCLTVDelta int64, err error) {
	decoded, err := l.lndClient.DecodePayReq(l.ctx, &lnrpc.PayReqString{PayReq: payreq})
	if err != nil {
		return "", 0, 0, err
	}
	return decoded.PaymentHash, uint64(decoded.NumMsat), decoded.CltvExpiry, nil
}

func (l *Client) PayInvoice(payreq string) (preImage string, err error) {
	_, amountMsat, _, err := l.DecodePayreq(payreq)
	if err != nil {
		return "", err
	}
	return l.sendPaymentV2(&routerrpc.SendPaymentRequest{
		PaymentRequest: payreq,
		TimeoutSeconds: 30,
		FeeLimitMsat:   defaultPaymentFeeLimitMsat(amountMsat),
	}, "PayInvoice")
}

func defaultPaymentFeeLimitMsat(amountMsat uint64) int64 {
	const smallPaymentMsat = 1_000 * 1_000

	if amountMsat <= smallPaymentMsat {
		return uint64ToInt64(amountMsat)
	}
	return uint64ToInt64(amountMsat / 20)
}

func uint64ToInt64(value uint64) int64 {
	if value > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(value)
}

func (l *Client) CheckChannel(shortChannelId string, amountSat uint64) (*lnrpc.Channel, error) {
	res, err := l.lndClient.ListChannels(l.ctx, &lnrpc.ListChannelsRequest{ActiveOnly: true})
	if err != nil {
		return nil, err
	}

	var channel *lnrpc.Channel
	for _, v := range res.Channels {
		channelShortId := lnwire.NewShortChanIDFromInt(v.ChanId)
		if channelShortId.String() == shortChannelId || LndShortChannelIdToCLShortChannelId(channelShortId) == shortChannelId {
			channel = v
			break
		}
	}
	if channel == nil {
		return nil, errors.New("channel not found")
	}
	if channel.LocalBalance < int64(amountSat) {
		return nil, errors.New("not enough outbound capacity to pay invoice")
	}

	return channel, nil
}

func (l *Client) GetPayreq(msatAmount uint64, preimageString string, swapId string, memo string, invoiceType swap.InvoiceType, expirySeconds, expiryCltv uint64) (string, error) {
	preimage, err := lightning.MakePreimageFromStr(preimageString)
	if err != nil {
		return "", err
	}

	payreq, err := l.lndClient.AddInvoice(l.ctx, &lnrpc.Invoice{
		ValueMsat:  int64(msatAmount),
		Memo:       memo,
		RPreimage:  preimage[:],
		Expiry:     int64(expirySeconds),
		CltvExpiry: expiryCltv,
	})
	if err != nil {
		return "", err
	}
	return payreq.PaymentRequest, nil
}

func (l *Client) AddPaymentCallback(f func(swapId string, invoiceType swap.InvoiceType)) {
	l.paymentWatcher.AddPaymentCallback(f)
}

// PayInvoiceViaChannel ensures that the invoice is paid via the direct channel
// to the peer. It takes the desired channel as the enforced first hop route.
func (l *Client) PayInvoiceViaChannel(payreq, scid string) (preimage string, err error) {
	return l.payInvoiceViaChannel(payreq, scid, 0)
}

func (l *Client) payInvoiceViaChannel(
	payreq,
	scid string,
	maxTotalCLTVDelta uint32,
	opts ...grpc.CallOption,
) (preimage string, err error) {
	decoded, err := l.lndClient.DecodePayReq(l.ctx, &lnrpc.PayReqString{PayReq: payreq})
	if err != nil {
		return "", err
	}
	channel, err := l.CheckChannel(scid, uint64(decoded.NumSatoshis))
	if err != nil {
		return "", err
	}
	request, err := buildDirectClaimPaymentRequest(payreq, decoded, channel, maxTotalCLTVDelta)
	if err != nil {
		return "", err
	}
	return l.sendPaymentV2(request, "PayInvoiceViaChannel", opts...)
}

func buildDirectClaimPaymentRequest(
	payreq string,
	decoded *lnrpc.PayReq,
	channel *lnrpc.Channel,
	maxTotalCLTVDelta uint32,
) (*routerrpc.SendPaymentRequest, error) {
	// Ensures that the invoice is paid via the direct channel to the peer.
	if decoded.GetDestination() != channel.RemotePubkey {
		return nil, fmt.Errorf("destination pubkey in invoice does not match remote pubkey of channel. \n\t\tdestination pubkey in invoice: %s, remote pubkey of channel: %s ", decoded.GetDestination(), channel.RemotePubkey)
	}
	cltvLimit := int32(decoded.GetCltvExpiry() + int64(routing.BlockPadding) + 1)
	if maxTotalCLTVDelta != 0 {
		if decoded.GetCltvExpiry() < 0 {
			return nil, fmt.Errorf("invalid invoice CLTV delta: %d", decoded.GetCltvExpiry())
		}
		requiredCLTVDelta64 := uint64(decoded.GetCltvExpiry()) + // #nosec G115 -- negative values rejected above.
			uint64(routing.BlockPadding)
		if requiredCLTVDelta64 > math.MaxUint32 {
			return nil, fmt.Errorf("invoice CLTV delta is too large: %d", requiredCLTVDelta64)
		}
		requiredCLTVDelta := uint32(requiredCLTVDelta64) // #nosec G115 -- bounded above.
		if err := swap.ValidateTotalCLTVDelta(requiredCLTVDelta, maxTotalCLTVDelta); err != nil {
			return nil, err
		}
		if maxTotalCLTVDelta >= math.MaxInt32 {
			return nil, errors.New("payment CLTV limit is too large")
		}
		cltvLimit = int32(maxTotalCLTVDelta + 1) // #nosec G115 -- bounded above.
	}
	return &routerrpc.SendPaymentRequest{
		PaymentRequest:  payreq,
		TimeoutSeconds:  30,
		CltvLimit:       cltvLimit,
		OutgoingChanIds: []uint64{channel.ChanId},
		MaxParts:        1,
	}, nil
}

func (l *Client) sendPaymentV2(
	req *routerrpc.SendPaymentRequest,
	operation string,
	opts ...grpc.CallOption,
) (string, error) {
	paymentStream, err := l.routerClient.SendPaymentV2(l.ctx, req, opts...)
	if err != nil {
		return "", err
	}
	for {
		res, err := paymentStream.Recv()
		if err != nil {
			return "", err
		}
		switch res.Status {
		case lnrpc.Payment_UNKNOWN:
			log.Debugf("%s: payment is unknown", operation)
		case lnrpc.Payment_SUCCEEDED:
			return res.PaymentPreimage, nil
		case lnrpc.Payment_IN_FLIGHT:
			log.Debugf("%s: payment still in flight", operation)
		case lnrpc.Payment_FAILED:
			return "", fmt.Errorf("payment failure %s", res.FailureReason)
		default:
			log.Debugf("%s: got unexpected payment status %d", operation, res.Status)
		}
		time.Sleep(time.Second)
	}
}

// RebalancePayment pays a claim invoice over the swap channel.
func (l *Client) RebalancePayment(
	payreq string,
	channelID string,
	maxTotalCLTVDelta uint32,
) (preimage string, err error) {
	// A stream retry resends the payment request without checking the swap
	// deadline. Let the action recover its outcome before another attempt.
	return l.payInvoiceViaChannel(payreq, channelID, maxTotalCLTVDelta, grpc_retry.Disable())
}

// RecoverClaimPayment checks an already-created outgoing payment without
// creating another HTLC. Only a missing or definitively failed payment permits
// the caller to start a new payment or release the cooperative-close key.
func (l *Client) RecoverClaimPayment(payreq string) (preimage string, err error) {
	// Recovery runs during startup. Return a snapshot so a held HTLC cannot
	// block startup, and bound the RPC in case the backend does not respond.
	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	decoded, err := l.lndClient.DecodePayReq(ctx, &lnrpc.PayReqString{PayReq: payreq})
	if err != nil {
		return "", err
	}
	paymentHash, err := hex.DecodeString(decoded.GetPaymentHash())
	if err != nil {
		return "", fmt.Errorf("decode payment hash: %w", err)
	}

	// NotFound is a definitive lookup result. The connection-wide stream
	// retry interceptor would hide it until this query's deadline expires.
	stream, err := l.routerClient.TrackPaymentV2(ctx, &routerrpc.TrackPaymentRequest{
		PaymentHash:       paymentHash,
		NoInflightUpdates: false,
	}, grpc_retry.Disable())
	if err != nil {
		return "", claimPaymentTrackingError(err)
	}
	payment, err := stream.Recv()
	if err != nil {
		return "", claimPaymentTrackingError(err)
	}
	switch payment.Status {
	case lnrpc.Payment_SUCCEEDED:
		if payment.PaymentPreimage == "" {
			return "", errors.New("successful claim payment has no preimage")
		}
		return payment.PaymentPreimage, nil
	case lnrpc.Payment_FAILED:
		return "", swap.ErrClaimPaymentFailed
	default:
		// Pending and unknown states remain unresolved. The swap action
		// schedules another check without retrying the payment itself.
		return "", fmt.Errorf("claim payment has unresolved status: %s", payment.Status)
	}
}

func claimPaymentTrackingError(err error) error {
	if status.Code(err) == codes.NotFound {
		return swap.ErrClaimPaymentNotFound
	}
	return fmt.Errorf("track claim payment: %w", err)
}

func (l *Client) SendMessage(peerId string, message []byte, messageType int) error {
	peerBytes, err := hex.DecodeString(peerId)
	if err != nil {
		return err
	}

	_, err = l.lndClient.SendCustomMessage(l.ctx, &lnrpc.SendCustomMessageRequest{
		Peer: peerBytes,
		Type: uint32(messageType),
		Data: message,
	})
	if err != nil {
		return err
	}
	return nil
}

func (l *Client) AddMessageHandler(f func(peerId string, msgType string, payload []byte) error) {
	l.messageListener.AddMessageHandler(f)
}

func (l *Client) PrepareOpeningTransaction(address string, amount uint64) (txId string, txHex string, err error) {
	return "", "", nil
}

func (l *Client) GetPeers() []string {
	res, err := l.lndClient.ListPeers(l.ctx, &lnrpc.ListPeersRequest{})
	if err != nil {
		log.Debugf("could not listpeers: %v", err)
		return nil
	}

	var peerlist []string
	for _, peer := range res.Peers {
		peerlist = append(peerlist, peer.PubKey)
	}
	return peerlist
}

// ProbePayment trying to pay via a route with a random payment hash
// that the receiver doesn't have the preimage of.
// The receiver node aren't able to settle the payment.
// When the probe is successful, the receiver will return
// a incorrect_or_unknown_payment_details error to the sender.
func (l *Client) ProbePayment(scid string, amountMsat uint64) (success bool, paymentError string, err error) {
	// maxRetries is the maximum number of retries for the probePayment.
	const maxRetries = 5
	// Set backoff retry to avoid swap failures
	// due to temporary channel failures such as `TemporaryChannelFailure`
	err = backoff.Retry(func() error {
		var innerErr error
		success, paymentError, innerErr = l.probePayment(scid, amountMsat)
		if innerErr != nil {
			return innerErr
		}
		if paymentError != "" {
			return fmt.Errorf("probePayment() %w", errors.New(paymentError))
		}
		if !success {
			return errors.New("probePayment() failed")
		}
		return nil
	}, backoff.WithMaxRetries(backoff.NewExponentialBackOff(), maxRetries))
	return success, paymentError, err
}

func (l *Client) probePayment(scid string, amountMsat uint64) (bool, string, error) {
	chsRes, err := l.lndClient.ListChannels(context.Background(), &lnrpc.ListChannelsRequest{})
	if err != nil {
		return false, "", fmt.Errorf("ListChannels() %w", err)
	}
	var channel *lnrpc.Channel
	for _, ch := range chsRes.GetChannels() {
		channelShortId := lnwire.NewShortChanIDFromInt(ch.ChanId)
		if channelShortId.String() == lightning.Scid(scid).LndStyle() {
			channel = ch
		}
	}
	if channel.GetChanId() == 0 {
		return false, "", fmt.Errorf("could not find a channel with scid: %s", scid)
	}
	v, err := route.NewVertexFromStr(channel.GetRemotePubkey())
	if err != nil {
		return false, "", fmt.Errorf("NewVertexFromStr() %w", err)
	}

	route, err := l.routerClient.BuildRoute(context.Background(), &routerrpc.BuildRouteRequest{
		AmtMsat:        int64(amountMsat),
		FinalCltvDelta: 9,
		OutgoingChanId: channel.GetChanId(),
		HopPubkeys:     [][]byte{v[:]},
	})
	if err != nil {
		return false, "", fmt.Errorf("BuildRoute() %w", err)
	}
	preimage, err := lightning.GetPreimage()
	if err != nil {
		return false, "", fmt.Errorf("GetPreimage() %w", err)
	}
	pHash, err := hex.DecodeString(preimage.Hash().String())
	if err != nil {
		return false, "", fmt.Errorf("DecodeString() %w", err)
	}

	attempt, err := l.routerClient.SendToRouteV2(context.Background(), &routerrpc.SendToRouteRequest{
		PaymentHash: pHash,
		Route:       route.GetRoute(),
	})
	if err != nil {
		return false, "", fmt.Errorf("SendToRouteV2() %w", err)
	}
	failure := attempt.GetFailure()
	if failure == nil {
		return false, "probe payment unexpectedly settled", nil
	}
	if failure.GetCode() != lnrpc.Failure_INCORRECT_OR_UNKNOWN_PAYMENT_DETAILS {
		failureReason := failure.GetCode().String()
		log.Debugf("send pay would fail. reason: %s", failureReason)
		return false, failureReason, nil
	}
	return true, "", nil
}

func LndShortChannelIdToCLShortChannelId(lndCI lnwire.ShortChannelID) string {
	return fmt.Sprintf("%dx%dx%d", lndCI.BlockHeight, lndCI.TxIndex, lndCI.TxPosition)
}
