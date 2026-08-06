// SPDX-License-Identifier: MIT
pragma solidity ^0.8.28;

// solhint-disable custom-errors,gas-custom-errors,function-max-lines,no-console

import { Script } from "forge-std/Script.sol";
import { console2 } from "forge-std/console2.sol";

import { ICS26Router } from "../contracts/ICS26Router.sol";
import { ICS20Transfer } from "../contracts/ICS20Transfer.sol";
import { ICS27GMP } from "../contracts/ICS27GMP.sol";
import { AttestationLightClient } from "../contracts/light-clients/attestation/AttestationLightClient.sol";
import { IICS02ClientMsgs } from "../contracts/msgs/IICS02ClientMsgs.sol";
import { ICS20Lib } from "../contracts/utils/ICS20Lib.sol";
import { ICS27Lib } from "../contracts/utils/ICS27Lib.sol";
import { IBCERC20 } from "../contracts/utils/IBCERC20.sol";
import { Escrow } from "../contracts/utils/Escrow.sol";
import { ICS27Account } from "../contracts/utils/ICS27Account.sol";
import { ERC1967Proxy } from "@openzeppelin-contracts/proxy/ERC1967/ERC1967Proxy.sol";
import { AccessManager } from "@openzeppelin-contracts/access/manager/AccessManager.sol";
import { DeployAccessManagerWithRoles } from "./deployments/DeployAccessManagerWithRoles.sol";

/// @title DeployCorridorHub
/// @notice Deploys the Eureka corridor contract set onto a Besu/QBFT chain and registers the
///         counterparty light client, in the shape the cbdc-node corridor expects.
///
/// @dev Derived from the upstream E2ETestDeploy, stripped to what this corridor uses: no SP1
///      verifiers, no IFT, no test ERC20. ICS27GMP is still deployed because
///      accessManagerSetTargetRoles writes a role for it and would revert on address(0).
///
///      Env:
///        ATTESTOR_ADDRESSES      comma-separated attestor addresses (DEC-31: 1 for v1, 4 from v2)
///        MIN_REQUIRED_SIGS       quorum (DEC-31: 1 for v1, 3 from v2)
///        INITIAL_HEIGHT          counterparty height the client starts trusting
///        INITIAL_TIMESTAMP       unix SECONDS for that height
///        ROLE_MANAGER            DEC-25: address(0) => proof submission open to anyone
///        CLIENT_ID               id to register on THIS chain, e.g. "client-0"
///        COUNTERPARTY_CLIENT_ID  the cbdc-node-side client id, e.g. "qbftclient-0"
contract DeployCorridorHub is Script, DeployAccessManagerWithRoles {
    function run() public {
        address[] memory attestors = vm.envAddress("ATTESTOR_ADDRESSES", ",");
        uint8 minSigs = uint8(vm.envUint("MIN_REQUIRED_SIGS"));
        uint64 initialHeight = uint64(vm.envUint("INITIAL_HEIGHT"));
        uint64 initialTimestamp = uint64(vm.envUint("INITIAL_TIMESTAMP"));
        address roleManager = vm.envAddress("ROLE_MANAGER");
        string memory counterpartyClientId = vm.envString("COUNTERPARTY_CLIENT_ID");

        vm.startBroadcast();

        // ── IBC core, behind ERC1967 proxies ────────────────────────────────
        AccessManager accessManager = new AccessManager(msg.sender);

        address router = address(
            new ERC1967Proxy(
                address(new ICS26Router()), abi.encodeCall(ICS26Router.initialize, (address(accessManager)))
            )
        );

        address transfer = address(
            new ERC1967Proxy(
                address(new ICS20Transfer()),
                abi.encodeCall(
                    ICS20Transfer.initialize,
                    (router, address(new Escrow()), address(new IBCERC20()), address(0), address(accessManager))
                )
            )
        );

        address gmp = address(
            new ERC1967Proxy(
                address(new ICS27GMP()),
                abi.encodeCall(ICS27GMP.initialize, (router, address(new ICS27Account()), address(accessManager)))
            )
        );

        // msg.sender takes ID_CUSTOMIZER_ROLE, which is what gates addClient with a chosen id.
        accessManagerSetTargetRoles(accessManager, router, transfer, gmp, true);
        accessManagerSetRoles(
            accessManager, new address[](0), new address[](0), new address[](0), msg.sender, msg.sender, msg.sender
        );

        ICS26Router(router).addIBCApp(ICS20Lib.DEFAULT_PORT_ID, transfer);
        ICS26Router(router).addIBCApp(ICS27Lib.DEFAULT_PORT_ID, gmp);

        // ── Counterparty light client ───────────────────────────────────────
        // With roleManager == address(0) the constructor opens PROOF_SUBMITTER_ROLE to everyone,
        // so no grant to the router is needed. With a non-zero roleManager it IS needed, or every
        // recv reverts AccessControlUnauthorizedAccount.
        address lightClient =
            address(new AttestationLightClient(attestors, minSigs, initialHeight, initialTimestamp, roleManager));

        // The merkle prefix MUST be a single EMPTY element. ICS24Host.prefixedPath appends the path
        // to the LAST prefix element and AttestationLightClient requires path.length == 1, so the
        // two-element ["ibc",""] form used on the Cosmos side yields InvalidPathLength(1,2) here.
        // addClient is irreversible: getting this wrong bricks the client permanently.
        bytes[] memory merklePrefix = new bytes[](1);
        merklePrefix[0] = bytes("");

        // The AUTO-ID overload, deliberately. validateCustomIBCIdentifier rejects any id starting
        // with "client-" or "channel-" — those prefixes are reserved for generated ids — so the
        // custom-id overload cannot produce the client-N naming the corridor already uses.
        string memory clientId =
            ICS26Router(router).addClient(IICS02ClientMsgs.CounterpartyInfo(counterpartyClientId, merklePrefix), lightClient);

        vm.stopBroadcast();

        console2.log("accessManager        ", address(accessManager));
        console2.log("ics26Router          ", router);
        console2.log("ics20Transfer        ", transfer);
        console2.log("ics27Gmp             ", gmp);
        console2.log("attestationLightClient", lightClient);
        console2.log("clientId             ", clientId);
        console2.log("counterpartyClientId ", counterpartyClientId);
    }
}
