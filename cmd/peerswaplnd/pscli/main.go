package main

import (
	"context"
	"fmt"
	log2 "log"
	"os"
	"path/filepath"
	"strings"

	"github.com/elementsproject/peerswap/cmd/peerswaplnd"
	"github.com/elementsproject/peerswap/peerswaprpc"
	"github.com/urfave/cli"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var GitCommit string

func main() {
	if err := newApp(peerswaplnd.DefaultDatadir).Run(os.Args); err != nil {
		log2.Fatal(err)
	}
}

func newApp(defaultDataDir string) *cli.App {
	app := cli.NewApp()
	app.Name = "pscli"
	app.Usage = "PeerSwap Cli"
	app.Flags = []cli.Flag{
		cli.StringFlag{
			Name:  "rpchost",
			Value: peerswaplnd.DefaultPeerswapHost,
			Usage: "peerswapd grpc address host:port",
		},
		cli.StringFlag{
			Name:   "tokenfile",
			Value:  filepath.Join(defaultDataDir, peerswaprpc.AuthTokenFileName),
			Usage:  "path to the token file in the datadir of peerswapd",
			EnvVar: "PEERSWAP_TOKENFILE",
		},
	}
	app.Commands = []cli.Command{
		swapOutCommand, swapInCommand, getSwapCommand, listSwapsCommand,
		listPeersCommand, reloadPolicyFileCommand, listRequestedSwapsCommand,
		liquidGetBalanceCommand, liquidGetAddressCommand, liquidSendToAddressCommand,
		stopCommand, listActiveSwapsCommand, allowSwapRequestsCommand, addPeerCommand, removePeerCommand,
		addSusPeerCommand, removeSusPeerCommand, getGlobalPremiumRateCommand, updateGlobalPremiumRateCommand,
		getPeerPremiumRateCommand, updatePremiumRateCommand, deletePeerPremiumRateCommand,
	}
	app.Version = fmt.Sprintf("commit: %s", GitCommit)
	return app
}

var (
	satAmountFlag = cli.Uint64Flag{
		Name:     "sat_amt",
		Usage:    "Amount of Sats to swap for",
		Required: true,
	}
	channelIdFlag = cli.Uint64Flag{
		Name:     "channel_id",
		Usage:    "channel id of channel to swap over",
		Required: true,
	}
	assetFlag = cli.StringFlag{
		Name:     "asset",
		Usage:    "asset to swap with: 'BTC' | 'LBTC'",
		Required: true,
	}
	swapIdFlag = cli.StringFlag{
		Name:     "id",
		Required: true,
	}
	liquidAddressFlag = cli.StringFlag{
		Name:     "address",
		Required: true,
	}
	allowFlag = cli.BoolFlag{
		Name:     "allow_swaps",
		Required: true,
	}
	pubkeyFlag = cli.StringFlag{
		Name:     "peer_pubkey",
		Required: true,
	}
	PremiumLimitRatePPMFlag = cli.Uint64Flag{
		Name:     "premium_limit_rate_ppm",
		Usage:    "premium limit for a swap in parts per million",
		Required: false,
	}
	operationFlag = cli.StringFlag{
		Name:     "operation",
		Usage:    "operation type: 'SWAP_IN' | 'SWAP_OUT'",
		Required: true,
	}
	rateFlag = cli.Int64Flag{
		Name:     "rate",
		Usage:    "premium rate in ppm",
		Required: true,
	}
	nodeIdFlag = cli.StringFlag{
		Name:     "node_id",
		Usage:    "node ID of the peer",
		Required: true,
	}
	listPageSizeFlag = cli.UintFlag{
		Name:  "page_size",
		Usage: "max number of items to return (0 = all)",
		Value: 100,
	}
	listPageTokenFlag = cli.StringFlag{
		Name:  "page_token",
		Usage: "paging token returned by the previous response",
	}
	listDescendingFlag = cli.BoolTFlag{
		Name:  "descending",
		Usage: "order by created_at descending (newest first)",
	}

	swapOutCommand = cli.Command{
		Name:  "swapout",
		Usage: "Perform a swap-out (sending lightning funds to receive onchain funds)",
		Flags: []cli.Flag{
			satAmountFlag,
			channelIdFlag,
			assetFlag,
			PremiumLimitRatePPMFlag,
		},
		Action: swapOut,
	}

	swapInCommand = cli.Command{
		Name:  "swapin",
		Usage: "Perform a swap-in (sending onchain funds to receive lightning funds)",
		Flags: []cli.Flag{
			satAmountFlag,
			channelIdFlag,
			assetFlag,
			PremiumLimitRatePPMFlag,
		},
		Action: swapIn,
	}

	getSwapCommand = cli.Command{
		Name:  "getswap",
		Usage: "Get a swap by its id",
		Flags: []cli.Flag{
			swapIdFlag,
		},
		Action: getSwap,
	}

	listSwapsCommand = cli.Command{
		Name:   "listswaps",
		Usage:  "lists swaps (paged by default)",
		Flags:  []cli.Flag{listPageSizeFlag, listPageTokenFlag, listDescendingFlag},
		Action: listSwaps,
	}

	listPeersCommand = cli.Command{
		Name:   "listpeers",
		Usage:  "lists peerswap-enabled peers (paged by default)",
		Flags:  []cli.Flag{listPageSizeFlag, listPageTokenFlag},
		Action: listPeers,
	}
	reloadPolicyFileCommand = cli.Command{
		Name:   "reloadpolicy",
		Usage:  "reloads the policy file and polls all peers with the new policy",
		Flags:  []cli.Flag{},
		Action: reloadPolicyFile,
	}
	listRequestedSwapsCommand = cli.Command{
		Name:  "listswaprequests",
		Usage: "lists recorded rejections of incoming swap requests by peer",
		Description: "Shows each recorded request and its rejection reason. " +
			"PeerSwap does not record requests that fail initial checks, including the allowlist check. " +
			"Previously saved entries remain visible.",
		Flags:  []cli.Flag{},
		Action: listRequestedSwaps,
	}
	liquidGetAddressCommand = cli.Command{
		Name:   "lbtc-getaddress",
		Usage:  "gets a new lbtc address",
		Flags:  []cli.Flag{},
		Action: liquidGetAddress,
	}
	liquidGetBalanceCommand = cli.Command{
		Name:   "lbtc-getbalance",
		Usage:  "gets the current lbtc balance",
		Flags:  []cli.Flag{},
		Action: liquidGetBalance,
	}
	liquidSendToAddressCommand = cli.Command{
		Name:  "lbtc-sendtoaddress",
		Usage: "sends the sat amount to a lbtc address",
		Flags: []cli.Flag{
			satAmountFlag,
			liquidAddressFlag,
		},
		Action: liquidSendToAddress,
	}
	listActiveSwapsCommand = cli.Command{
		Name:   "listactiveswaps",
		Usage:  "list active swaps",
		Flags:  []cli.Flag{listPageSizeFlag, listPageTokenFlag, listDescendingFlag},
		Action: listActiveSwaps,
	}
	allowSwapRequestsCommand = cli.Command{
		Name:  "allowswaprequests",
		Usage: "Sets peerswap to allow incoming swap requests (used for updating=",
		Flags: []cli.Flag{
			allowFlag,
		},
		Action: allowSwaps,
	}
	addPeerCommand = cli.Command{
		Name:  "addpeer",
		Usage: "Adds a peer to the allowlist",
		Flags: []cli.Flag{
			pubkeyFlag,
		},
		Action: addPeer,
	}
	removePeerCommand = cli.Command{
		Name:  "removepeer",
		Usage: "Removes a peer from the allowlist",
		Flags: []cli.Flag{
			pubkeyFlag,
		},
		Action: removePeer,
	}
	addSusPeerCommand = cli.Command{
		Name:  "addsuspeer",
		Usage: "Adds a peer to the suspicious peer list",
		Flags: []cli.Flag{
			pubkeyFlag,
		},
		Action: addSusPeer,
	}
	removeSusPeerCommand = cli.Command{
		Name:  "removesuspeer",
		Usage: "Removes a peer from the suspicious peer list",
		Flags: []cli.Flag{
			pubkeyFlag,
		},
		Action: removeSusPeer,
	}
	stopCommand = cli.Command{
		Name:   "stop",
		Usage:  "stops the peerswap daemon",
		Flags:  []cli.Flag{},
		Action: stopPeerswap,
	}
	getGlobalPremiumRateCommand = cli.Command{
		Name:  "getglobalpremiumrate",
		Usage: "Get the default premium rate for a specific asset and operation",
		Flags: []cli.Flag{
			assetFlag,
			operationFlag,
		},
		Action: getGlobalPremiumRate,
	}
	updateGlobalPremiumRateCommand = cli.Command{
		Name:  "updateglobalpremiumrate",
		Usage: "Update the default premium rate for a specific asset and operation",
		Flags: []cli.Flag{
			assetFlag,
			operationFlag,
			rateFlag,
		},
		Action: updateGlobalPremiumRate,
	}
	deletePeerPremiumRateCommand = cli.Command{
		Name:  "deletepeerpremiumrate",
		Usage: "Delete the premium rate for a specific peer, asset, and operation",
		Flags: []cli.Flag{
			nodeIdFlag,
			assetFlag,
			operationFlag,
		},
		Action: deletePeerPremiumRate,
	}
	getPeerPremiumRateCommand = cli.Command{
		Name:  "getpeerpremiumrate",
		Usage: "Get the premium rate for a specific peer, asset, and operation",
		Flags: []cli.Flag{
			nodeIdFlag,
			assetFlag,
			operationFlag,
		},
		Action: getPeerPremiumRate,
	}
	updatePremiumRateCommand = cli.Command{
		Name:  "updatepremiumrate",
		Usage: "Update the premium rate for a specific peer, asset, and operation",
		Flags: []cli.Flag{
			nodeIdFlag,
			assetFlag,
			operationFlag,
			rateFlag,
		},
		Action: updatePremiumRate,
	}
)

func swapIn(ctx *cli.Context) error {

	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.SwapIn(context.Background(), &peerswaprpc.SwapInRequest{
		ChannelId:           ctx.Uint64(channelIdFlag.Name),
		SwapAmount:          ctx.Uint64(satAmountFlag.Name),
		Asset:               ctx.String(assetFlag.Name),
		PremiumLimitRatePpm: ctx.Int64(PremiumLimitRatePPMFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func swapOut(ctx *cli.Context) error {

	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.SwapOut(context.Background(), &peerswaprpc.SwapOutRequest{
		ChannelId:           ctx.Uint64(channelIdFlag.Name),
		SwapAmount:          ctx.Uint64(satAmountFlag.Name),
		Asset:               ctx.String(assetFlag.Name),
		PremiumLimitRatePpm: ctx.Int64(PremiumLimitRatePPMFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func getSwap(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.GetSwap(context.Background(), &peerswaprpc.GetSwapRequest{
		SwapId: ctx.String(swapIdFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func listSwaps(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.ListSwaps(context.Background(), &peerswaprpc.ListSwapsRequest{
		PageSize:   uint32(ctx.Uint(listPageSizeFlag.Name)),
		PageToken:  ctx.String(listPageTokenFlag.Name),
		Descending: ctx.Bool(listDescendingFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func listPeers(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.ListPeers(context.Background(), &peerswaprpc.ListPeersRequest{
		PageSize:  uint32(ctx.Uint(listPageSizeFlag.Name)),
		PageToken: ctx.String(listPageTokenFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func reloadPolicyFile(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.ReloadPolicyFile(context.Background(), &peerswaprpc.ReloadPolicyFileRequest{})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func listRequestedSwaps(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.ListRequestedSwaps(context.Background(), &peerswaprpc.ListRequestedSwapsRequest{})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func liquidGetAddress(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.LiquidGetAddress(context.Background(), &peerswaprpc.GetAddressRequest{})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func liquidGetBalance(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.LiquidGetBalance(context.Background(), &peerswaprpc.GetBalanceRequest{})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func liquidSendToAddress(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.LiquidSendToAddress(context.Background(), &peerswaprpc.SendToAddressRequest{
		Address:   ctx.String(liquidAddressFlag.Name),
		SatAmount: ctx.Uint64(satAmountFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func listActiveSwaps(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.ListActiveSwaps(context.Background(), &peerswaprpc.ListSwapsRequest{
		PageSize:   uint32(ctx.Uint(listPageSizeFlag.Name)),
		PageToken:  ctx.String(listPageTokenFlag.Name),
		Descending: ctx.Bool(listDescendingFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func allowSwaps(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.AllowSwapRequests(context.Background(), &peerswaprpc.AllowSwapRequestsRequest{
		Allow: ctx.Bool(allowFlag.Name),
	})
	if err != nil {
		return err
	}

	printRespJSON(res)
	return nil
}

func addPeer(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := client.AddPeer(context.Background(), &peerswaprpc.AddPeerRequest{
		PeerPubkey: ctx.String(pubkeyFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func removePeer(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := client.RemovePeer(context.Background(), &peerswaprpc.RemovePeerRequest{
		PeerPubkey: ctx.String(pubkeyFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func addSusPeer(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := client.AddSusPeer(context.Background(), &peerswaprpc.AddPeerRequest{
		PeerPubkey: ctx.String(pubkeyFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func removeSusPeer(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := client.RemoveSusPeer(context.Background(), &peerswaprpc.RemovePeerRequest{
		PeerPubkey: ctx.String(pubkeyFlag.Name),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func stopPeerswap(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.Stop(context.Background(), &peerswaprpc.Empty{})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func getGlobalPremiumRate(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.GetGlobalPremiumRate(context.Background(), &peerswaprpc.GetGlobalPremiumRateRequest{
		Asset:     peerswaprpc.AssetType(peerswaprpc.AssetType_value[strings.ToUpper(ctx.String(assetFlag.Name))]),
		Operation: peerswaprpc.OperationType(peerswaprpc.OperationType_value[strings.ToUpper(ctx.String(operationFlag.Name))]),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func updateGlobalPremiumRate(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.UpdateGlobalPremiumRate(context.Background(), &peerswaprpc.UpdateGlobalPremiumRateRequest{
		Rate: &peerswaprpc.PremiumRate{
			Asset:          peerswaprpc.AssetType(peerswaprpc.AssetType_value[strings.ToUpper(ctx.String(assetFlag.Name))]),
			Operation:      peerswaprpc.OperationType(peerswaprpc.OperationType_value[strings.ToUpper(ctx.String(operationFlag.Name))]),
			PremiumRatePpm: ctx.Int64(rateFlag.Name),
		},
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func getPeerPremiumRate(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.GetPremiumRate(context.Background(), &peerswaprpc.GetPremiumRateRequest{
		NodeId:    ctx.String(nodeIdFlag.Name),
		Asset:     peerswaprpc.AssetType(peerswaprpc.AssetType_value[strings.ToUpper(ctx.String(assetFlag.Name))]),
		Operation: peerswaprpc.OperationType(peerswaprpc.OperationType_value[strings.ToUpper(ctx.String(operationFlag.Name))]),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func updatePremiumRate(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.UpdatePremiumRate(context.Background(), &peerswaprpc.UpdatePremiumRateRequest{
		NodeId: ctx.String(nodeIdFlag.Name),
		Rate: &peerswaprpc.PremiumRate{
			Asset:          peerswaprpc.AssetType(peerswaprpc.AssetType_value[strings.ToUpper(ctx.String(assetFlag.Name))]),
			Operation:      peerswaprpc.OperationType(peerswaprpc.OperationType_value[strings.ToUpper(ctx.String(operationFlag.Name))]),
			PremiumRatePpm: ctx.Int64(rateFlag.Name),
		},
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func deletePeerPremiumRate(ctx *cli.Context) error {
	client, cleanup, err := getClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := client.DeletePremiumRate(context.Background(), &peerswaprpc.DeletePremiumRateRequest{
		NodeId:    ctx.String(nodeIdFlag.Name),
		Asset:     peerswaprpc.AssetType(peerswaprpc.AssetType_value[strings.ToUpper(ctx.String(assetFlag.Name))]),
		Operation: peerswaprpc.OperationType(peerswaprpc.OperationType_value[strings.ToUpper(ctx.String(operationFlag.Name))]),
	})
	if err != nil {
		return err
	}
	printRespJSON(res)
	return nil
}

func getClient(ctx *cli.Context) (peerswaprpc.PeerSwapClient, func(), error) {
	rpcServer := ctx.GlobalString("rpchost")

	tokenFile := ctx.GlobalString("tokenfile")
	token, err := peerswaprpc.ReadAuthToken(tokenFile)
	if err != nil {
		return nil, nil, fmt.Errorf("could not read peerswapd RPC token: %w. "+
			"Use --tokenfile to specify a different file", err)
	}

	conn, err := getClientConn(rpcServer, token)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = conn.Close() }

	psClient := peerswaprpc.NewPeerSwapClient(conn)
	return psClient, cleanup, nil
}

func getClientConn(address, token string) (*grpc.ClientConn, error) {
	maxMsgRecvSize := grpc.MaxCallRecvMsgSize(1 * 1024 * 1024 * 200)
	opts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(maxMsgRecvSize),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(peerswaprpc.NewAuthCredentials(token)),
	}

	conn, err := grpc.Dial(address, opts...)
	if err != nil {
		return nil, fmt.Errorf("unable to connect to RPC server: %v",
			err)
	}

	return conn, nil
}

func printRespJSON(resp proto.Message) {
	jsonbytes, err := protojson.MarshalOptions{
		Multiline:       true,
		Indent:          "  ",
		AllowPartial:    false,
		UseProtoNames:   true,
		UseEnumNumbers:  false,
		EmitUnpopulated: true,
		Resolver:        nil,
	}.Marshal(resp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "internal: can not marshal proto message")
	}
	fmt.Println(string(jsonbytes))
}
