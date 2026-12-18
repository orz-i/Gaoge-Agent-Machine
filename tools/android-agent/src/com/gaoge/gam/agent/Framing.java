/*
 * Copyright 2026 Gaoge Agent Machine contributors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package com.gaoge.gam.agent;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.ByteBuffer;
import java.nio.charset.CharacterCodingException;
import java.nio.charset.CharsetDecoder;
import java.nio.charset.CodingErrorAction;
import java.nio.charset.StandardCharsets;

/** Binary length-prefixed JSON framing used by the local socket protocol. */
public final class Framing {
    public static final int MAX_HEADER_BYTES = 4 * 1024 * 1024;
    public static final int MAX_PAYLOAD_BYTES = 16 * 1024 * 1024;

    private Framing() {
    }

    public static final class Frame {
        public final JSONObject header;
        public final byte[] payload;

        public Frame(JSONObject header, byte[] payload) {
            this.header = header;
            this.payload = payload;
        }
    }

    public static final class ProtocolException extends IOException {
        public ProtocolException(String message) {
            super(message);
        }
    }

    /**
     * Reads one complete frame. A null result means a clean EOF before a new
     * frame started.
     */
    public static Frame readFrame(InputStream input) throws IOException {
        byte[] lengthBytes = new byte[4];
        int first = input.read();
        if (first < 0) {
            return null;
        }
        lengthBytes[0] = (byte) first;
        readFully(input, lengthBytes, 1, 3);

        long headerLength = ((long) (lengthBytes[0] & 0xff) << 24)
                | ((long) (lengthBytes[1] & 0xff) << 16)
                | ((long) (lengthBytes[2] & 0xff) << 8)
                | (long) (lengthBytes[3] & 0xff);
        if (headerLength < 1 || headerLength > MAX_HEADER_BYTES) {
            throw new ProtocolException("invalid header length");
        }

        byte[] headerBytes = new byte[(int) headerLength];
        readFully(input, headerBytes, 0, headerBytes.length);
        String json = decodeUtf8(headerBytes);
        final JSONObject header;
        try {
            header = new JSONObject(json);
        } catch (JSONException e) {
            throw new ProtocolException("invalid JSON header");
        }

        int payloadLength = payloadLength(header);
        byte[] payload = payloadLength == 0 ? new byte[0] : new byte[payloadLength];
        if (payloadLength > 0) {
            readFully(input, payload, 0, payloadLength);
        }
        return new Frame(header, payload);
    }

    /** Writes one frame and flushes while holding the caller's single write lock. */
    public static void writeFrame(OutputStream output, JSONObject header, byte[] payload,
            Object writeLock) throws IOException {
        byte[] actualPayload = payload == null ? new byte[0] : payload;
        if (actualPayload.length > MAX_PAYLOAD_BYTES) {
            throw new ProtocolException("payload too large");
        }

        int declaredPayload = payloadLengthForWrite(header);
        if (declaredPayload != actualPayload.length) {
            throw new ProtocolException("payload length mismatch");
        }

        byte[] headerBytes = header.toString().getBytes(StandardCharsets.UTF_8);
        if (headerBytes.length < 1 || headerBytes.length > MAX_HEADER_BYTES) {
            throw new ProtocolException("invalid encoded header length");
        }

        synchronized (writeLock) {
            output.write((headerBytes.length >>> 24) & 0xff);
            output.write((headerBytes.length >>> 16) & 0xff);
            output.write((headerBytes.length >>> 8) & 0xff);
            output.write(headerBytes.length & 0xff);
            output.write(headerBytes);
            if (actualPayload.length > 0) {
                output.write(actualPayload);
            }
            output.flush();
        }
    }

    private static int payloadLength(JSONObject header) throws ProtocolException {
        if (!header.has("payloadBytes")) {
            return 0;
        }
        Object value = header.opt("payloadBytes");
        if (!(value instanceof Integer) && !(value instanceof Long)) {
            throw new ProtocolException("payloadBytes must be an integer");
        }
        long length = ((Number) value).longValue();
        if (length <= 0 || length > MAX_PAYLOAD_BYTES) {
            throw new ProtocolException("invalid payload length");
        }
        return (int) length;
    }

    private static int payloadLengthForWrite(JSONObject header) throws ProtocolException {
        if (!header.has("payloadBytes")) {
            return 0;
        }
        return payloadLength(header);
    }

    private static String decodeUtf8(byte[] bytes) throws ProtocolException {
        CharsetDecoder decoder = StandardCharsets.UTF_8.newDecoder()
                .onMalformedInput(CodingErrorAction.REPORT)
                .onUnmappableCharacter(CodingErrorAction.REPORT);
        try {
            return decoder.decode(ByteBuffer.wrap(bytes)).toString();
        } catch (CharacterCodingException e) {
            throw new ProtocolException("header is not valid UTF-8");
        }
    }

    private static void readFully(InputStream input, byte[] buffer, int offset, int length)
            throws IOException {
        int remaining = length;
        int position = offset;
        while (remaining > 0) {
            int count = input.read(buffer, position, remaining);
            if (count < 0) {
                throw new IOException("unexpected EOF");
            }
            if (count == 0) {
                int one = input.read();
                if (one < 0) {
                    throw new IOException("unexpected EOF");
                }
                buffer[position++] = (byte) one;
                remaining--;
            } else {
                position += count;
                remaining -= count;
            }
        }
    }
}
