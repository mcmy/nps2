"""Run with python3 tests/udp_first_packet.py /path/to/nps /path/to/npc."""
import asyncio
import collections
import contextlib
import json
import pathlib
import secrets
import socket
import sys
import tempfile


HOST = "127.0.0.1"


def free_port():
    with socket.socket() as sock:
        sock.bind((HOST, 0))
        return sock.getsockname()[1]


async def relay(reader, writer):
    try:
        while data := await reader.read(65536):
            await asyncio.sleep(0.175)
            writer.write(data)
            await writer.drain()
    finally:
        writer.close()


async def check(nps, npc, root):
    loop = asyncio.get_running_loop()
    bridge, udp, link = (free_port() for _ in range(3))
    keys = [secrets.token_hex(16) for _ in range(2)]
    counts = collections.Counter()

    async def delay_bridge(reader, writer):
        upstream, output = await asyncio.open_connection(HOST, bridge)
        await asyncio.gather(relay(reader, output), relay(upstream, writer))

    class Echo(asyncio.DatagramProtocol):
        def connection_made(self, transport):
            self.transport = transport

        def datagram_received(self, data, addr):
            counts[data] += 1
            self.transport.sendto(data, addr)

    async with contextlib.AsyncExitStack() as stack:
        proxy = await asyncio.start_server(delay_bridge, HOST, 0)
        await stack.enter_async_context(proxy)
        target, _ = await loop.create_datagram_endpoint(Echo, local_addr=(HOST, 0))
        stack.callback(target.close)
        echo_port = target.get_extra_info("sockname")[1]
        cfg = root / "conf"
        cfg.mkdir()
        conf = dict(bridge_ip=HOST, bridge_tcp_port=bridge, http_proxy_port=0,
                    https_proxy_port=0, web_port=0, p2p_port=0, secure_mode="false",
                    allow_rate_limit="true", log="stdout")
        for transport in ("tls", "ws", "wss", "kcp", "quic"):
            conf[f"bridge_{transport}_port"] = 0
        (cfg / "nps.conf").write_text("\n".join(f"{k}={v}" for k, v in conf.items()))
        clients = [dict(Id=i, VerifyKey=k, Status=True, ConfigConnAllow=True, Flow={}, Cnf={})
                   for i, k in enumerate(keys, 3)]
        (cfg / "clients.json").write_text(json.dumps(clients))
        base = dict(ServerIp=HOST, Status=True, Flow={}, Target=dict(TargetStr=f"{HOST}:{echo_port}"))
        tasks = [dict(base, Id=10, Client=dict(Id=4), Mode="udp", Port=udp, RateLimit=610),
                 dict(base, Id=11, Client=dict(Id=3), Mode="clientlink", Port=link,
                      TargetClientId=4, TargetPort=echo_port, LinkProtocol="all", LinkRateLimit=610)]
        (cfg / "tasks.json").write_text(json.dumps(tasks))

        async def start(tag, *args):
            log = stack.enter_context((root / (tag + ".log")).open("wb"))
            process = await asyncio.create_subprocess_exec(*args, cwd=root, stdout=log, stderr=log)

            async def stop():
                if process.returncode is None:
                    process.kill()
                await process.wait()

            stack.push_async_callback(stop)

        await start("server", nps, "-c", str(root))
        await asyncio.sleep(1)
        for i, key in enumerate(keys):
            await start(f"npc{i}", npc, "-server", f"{HOST}:{proxy.sockets[0].getsockname()[1]}",
                        "-vkey", key, "-type", "tcp")

        # The ClientLink TCP and UDP listeners are installed together.
        for _ in range(160):
            try:
                _, writer = await asyncio.open_connection(HOST, link)
                writer.close()
                await writer.wait_closed()
                break
            except ConnectionRefusedError:
                await asyncio.sleep(0.25)
        else:
            raise AssertionError("ClientLink listener did not start")

        for name, port in (("udp", udp), ("clientlink", link)):
            sources = []
            for seq in range(4):
                sock = stack.enter_context(socket.socket(type=socket.SOCK_DGRAM))
                sock.setblocking(False)
                payload = f"{name}/{seq}".encode()
                sock.connect((HOST, port))
                await loop.sock_sendall(sock, payload)
                sources.append((sock, payload))
            for sock, payload in sources:
                reply = await asyncio.wait_for(loop.sock_recv(sock, 1024), 12)
                assert reply == payload, (payload, reply)
        await asyncio.sleep(0.7)
        assert counts == {f"{name}/{seq}".encode(): 1 for name in ("udp", "clientlink") for seq in range(4)}, counts
        print("350 ms bridge RTT: 4/4 distinct UDP sources per path, one delivery and matching echo each")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as folder:
        try:
            asyncio.run(check(*(str(pathlib.Path(p).resolve()) for p in sys.argv[1:]),
                              pathlib.Path(folder)))
        except Exception:
            for log in pathlib.Path(folder).glob("*.log"):
                print(log.name, log.read_text(errors="replace")[-1800:], file=sys.stderr)
            raise
