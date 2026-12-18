export namespace main {
	
	export class BridgeStatus {
	    bridgeUrl: string;
	    platform?: string;
	    ownsDaemon: boolean;
	    canStopDaemon: boolean;
	    daemonMode: string;
	    activeLoops: number;
	    waitingLoops: number;
	    needsSyncPoll: boolean;
	    pendingSyncCount: number;
	    healthReachable: boolean;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new BridgeStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.bridgeUrl = source["bridgeUrl"];
	        this.platform = source["platform"];
	        this.ownsDaemon = source["ownsDaemon"];
	        this.canStopDaemon = source["canStopDaemon"];
	        this.daemonMode = source["daemonMode"];
	        this.activeLoops = source["activeLoops"];
	        this.waitingLoops = source["waitingLoops"];
	        this.needsSyncPoll = source["needsSyncPoll"];
	        this.pendingSyncCount = source["pendingSyncCount"];
	        this.healthReachable = source["healthReachable"];
	        this.reason = source["reason"];
	    }
	}
	export class QuitResult {
	    willQuit: boolean;
	    canStopDaemon: boolean;
	    daemonStopped: boolean;
	    status: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new QuitResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.willQuit = source["willQuit"];
	        this.canStopDaemon = source["canStopDaemon"];
	        this.daemonStopped = source["daemonStopped"];
	        this.status = source["status"];
	        this.message = source["message"];
	    }
	}

}

