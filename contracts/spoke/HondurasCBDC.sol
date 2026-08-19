// SPDX-License-Identifier: MIT
pragma solidity ^0.8.28;

import { ERC20 } from "@openzeppelin-contracts/token/ERC20/ERC20.sol";

/// @notice Spoke-side representation of Honduras CBDC, pre-registered with
/// ICS20Transfer.setCustomERC20 BEFORE the first packet.
///
/// WHY THIS CONTRACT EXISTS
///
/// ICS-20 carries only the denom string, so name, symbol and decimals never
/// cross the boundary. Left alone, ICS20Transfer auto-deploys an IBCERC20 whose
/// name() returns the raw trace ("transfer/client-1/acbdc"). IBCERC20 at
/// solidity-v3.0.2 has custom-metadata storage but NO setter -- setMetadata was
/// removed in v3.0.0 -- so the name cannot be corrected after the fact.
///
/// Pre-registering this token wins the same way genesis-seeded bank metadata
/// wins on the Cosmos side: _getOrCreateIBCERC20 consults the mapping first and
/// only auto-deploys when it is empty. The registration is therefore a
/// DEPLOY-ORDER requirement, not a fix-up: setCustomERC20 reverts once a denom
/// is mapped.
contract HondurasCBDC is ERC20 {
    /// @notice The only address allowed to mint and burn: the ICS20Transfer proxy.
    address public immutable ICS20;

    error OnlyICS20();

    constructor(address ics20) ERC20("Honduras CBDC", "HNL") {
        ICS20 = ics20;
    }

    modifier onlyICS20() {
        require(msg.sender == ICS20, OnlyICS20());
        _;
    }

    /// @dev Mint target is the per-client Escrow, not the end recipient.
    function mint(address mintAddress, uint256 amount) external onlyICS20 {
        _mint(mintAddress, amount);
    }

    function burn(address burnAddress, uint256 amount) external onlyICS20 {
        _burn(burnAddress, amount);
    }
}
